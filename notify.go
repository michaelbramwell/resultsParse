package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

var notifierPath string

// notify posts via the ResultsNotifier helper so a click reveals the paths in Finder;
// falls back to osascript (no click action) if the helper is missing or fails.
func notify(title, msg string, reveal ...string) {
	if _, err := os.Stat(notifierPath); err == nil {
		args := []string{"-title", title, "-message", msg}
		for _, p := range reveal {
			args = append(args, "-open", p)
		}
		// bounded: first run waits on the user answering the permission prompt
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, notifierPath, args...).CombinedOutput()
		if err == nil {
			slog.Debug("notification sent", "title", title, "reveal", reveal)
			return
		}
		slog.Error("notifier failed, falling back to osascript", "err", err, "output", string(out))
	}
	// text goes in as argv so filenames can't break out of the AppleScript
	script := []string{
		"-e", "on run argv",
		"-e", `display notification (item 2 of argv) with title (item 1 of argv) sound name "Glass"`,
		"-e", "end run",
	}
	if out, err := exec.Command("osascript", append(script, title, msg)...).CombinedOutput(); err != nil {
		slog.Error("notification failed", "err", err, "output", string(out))
		return
	}
	slog.Debug("notification sent via osascript", "title", title)
}

var (
	alertMu   sync.Mutex
	lastAlert = map[string]time.Time{}
)

// alert reports a non-file problem (watcher, startup…), at most once per key every 5 minutes.
func alert(key, title, msg string) {
	alertMu.Lock()
	if t, ok := lastAlert[key]; ok && time.Since(t) < 5*time.Minute {
		alertMu.Unlock()
		slog.Debug("alert suppressed", "key", key)
		return
	}
	lastAlert[key] = time.Now()
	alertMu.Unlock()
	notify(title, msg)
}

// batch groups results so dropping 10 files gives one notification, not 10.
type batch struct {
	mu      sync.Mutex
	active  int
	gen     int
	started time.Time
	ended   time.Time
	results []result
	quiet   time.Duration
	manual  bool // -once mode: caller flushes explicitly
	report  func([]result) []reportResult
}

func (b *batch) begin() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == 0 && len(b.results) == 0 {
		b.started = time.Now()
	}
	b.active++
	b.gen++
}

func (b *batch) skip() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	b.maybeFlushLocked()
}

func (b *batch) done(r result) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	b.ended = time.Now()
	b.results = append(b.results, r)
	b.maybeFlushLocked()
}

// maybeFlushLocked waits a short quiet period so files dropped in quick succession share one notification.
func (b *batch) maybeFlushLocked() {
	if b.manual || b.active > 0 || len(b.results) == 0 {
		return
	}
	gen := b.gen
	time.AfterFunc(b.quiet, func() {
		b.mu.Lock()
		if b.gen != gen || b.active > 0 {
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		b.flush()
	})
}

func (b *batch) flush() {
	b.mu.Lock()
	results, took := b.results, b.ended.Sub(b.started)
	b.results = nil
	b.mu.Unlock()
	if len(results) == 0 {
		return
	}
	var reports []reportResult
	if b.report != nil {
		reports = b.report(results)
	}
	title, msg := summarize(results, reports, took)
	slog.Info("batch finished", "title", title, "summary", msg)
	notify(title, msg, revealPaths(results, reports)...)
}

// revealPaths picks what Finder highlights on click: the CSV (or errors.txt) for one file,
// the output folders plus participation report PDFs for a batch (all in one parent, so one Finder window).
func revealPaths(results []result, reports []reportResult) []string {
	if len(results) == 1 {
		r := results[0]
		switch {
		case r.err != nil && r.outDir != "":
			return []string{filepath.Join(r.outDir, "errors.txt")}
		case r.err == nil:
			return r.csvs
		}
		return nil
	}
	var dirs []string
	for _, r := range results {
		if r.outDir != "" {
			dirs = append(dirs, r.outDir)
		}
	}
	for _, r := range reports {
		if r.err == nil {
			dirs = append(dirs, r.pdf)
		}
	}
	return dirs
}

func summarize(results []result, reports []reportResult, took time.Duration) (string, string) {
	title, msg := summarizeConversions(results, took)
	for _, r := range reports {
		if r.err != nil {
			return title + "; participation report FAILED", fmt.Sprintf("%s report: %v. %s", r.festival, r.err, msg)
		}
	}
	for _, r := range reports {
		if len(r.warnings) > 0 {
			return "Participation report needs review", fmt.Sprintf("Counts differ from the timing system: %s. %s", r.warnings[0], msg)
		}
	}
	if len(reports) > 0 {
		msg += ". Participation report updated."
	}
	return title, msg
}

func summarizeConversions(results []result, took time.Duration) (string, string) {
	var failed []result
	rows, warns := 0, 0
	for _, r := range results {
		if r.err != nil {
			failed = append(failed, r)
		}
		rows += r.rows
		warns += len(r.warnings)
	}
	ok := len(results) - len(failed)
	secs := took.Round(100 * time.Millisecond)

	if len(failed) > 0 {
		title := "Results conversion FAILED"
		if ok > 0 {
			title = fmt.Sprintf("Results: %d converted, %d failed", ok, len(failed))
		}
		first := failed[0]
		msg := fmt.Sprintf("%s: %v", filepath.Base(first.src), first.err)
		if len(failed) > 1 {
			msg += fmt.Sprintf(" (+%d more — see errors.txt in the -failed folders)", len(failed)-1)
		}
		return title, msg
	}

	var msg string
	if ok == 1 {
		msg = fmt.Sprintf("%s → %s (%d rows, %s)", filepath.Base(results[0].src), filepath.Base(results[0].outDir), rows, secs)
	} else {
		msg = fmt.Sprintf("%d files → CSV, all verified (%d rows, %s)", ok, rows, secs)
	}
	if warns > 0 {
		return fmt.Sprintf("Results converted with %d warning(s)", warns), msg + ". See log for details."
	}
	return "Results converted", msg
}
