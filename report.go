package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type reportResult struct {
	festival string
	pdf      string
	warnings []string
	err      error
}

// statsPath is the per-event stats file written beside the event's CSV.
func statsPath(csvPath string) string {
	return strings.TrimSuffix(csvPath, ".csv") + "-stats.csv"
}

// writeEventStats computes finisher stats from a verified CSV and writes them beside it;
// returned warnings are disagreements with the timing system's own totals.
func writeEventStats(src, csvPath string) ([]string, error) {
	id := parseEventName(strings.TrimSuffix(filepath.Base(src), filepath.Ext(src)))
	s, err := computeEventStats(csvPath, id)
	if err != nil {
		return nil, err
	}
	_, problems := s.reconcile()
	return problems, writeStatsCSV(statsPath(csvPath), s)
}

var reportMu sync.Mutex // batches can flush concurrently; one rebuild at a time

// rebuildReports refreshes the participation report of every festival touched by a successful conversion.
func rebuildReports(outRoot string, results []result) []reportResult {
	festivals := map[string]bool{}
	for _, r := range results {
		if r.err == nil {
			festivals[parseEventName(baseName(r.src)).festival] = true
		}
	}
	names := make([]string, 0, len(festivals))
	for f := range festivals {
		names = append(names, f)
	}
	sort.Strings(names)

	reportMu.Lock()
	defer reportMu.Unlock()
	var out []reportResult
	for _, fest := range names {
		t := time.Now()
		pdf, warnings, err := buildFestivalReport(outRoot, fest)
		switch {
		case err != nil:
			slog.Error("participation report failed", "festival", fest, "err", err)
		default:
			for _, w := range warnings {
				slog.Warn("participation figures disagree with timing system", "festival", fest, "detail", w)
			}
			slog.Info("participation report updated", "festival", fest, "pdf", pdf, "warnings", len(warnings), "took", time.Since(t).Round(time.Millisecond))
		}
		out = append(out, reportResult{festival: fest, pdf: pdf, warnings: warnings, err: err})
	}
	return out
}

func baseName(p string) string { return strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)) }

var dirStampRe = regexp.MustCompile(`-(\d{8}-\d{6})(?:-(\d+))?$`)

type eventSource struct {
	id    eventID
	csv   string
	stamp string // sortable conversion time from the folder name
}

// latestEvents finds, per event number, the most recent successful conversion for a festival,
// so a re-dropped (corrected) file replaces the earlier one instead of double counting.
func latestEvents(outRoot, festival string) ([]eventSource, error) {
	dirs, err := os.ReadDir(outRoot)
	if err != nil {
		return nil, err
	}
	latest := map[int]eventSource{}
	for _, d := range dirs {
		m := dirStampRe.FindStringSubmatch(d.Name())
		if !d.IsDir() || m == nil {
			continue // also skips *-failed folders
		}
		stamp := fmt.Sprintf("%s-%06s", m[1], m[2])
		dir := filepath.Join(outRoot, d.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		var src string
		var csvs []string
		for _, e := range entries {
			switch name := e.Name(); {
			case isCandidate(name):
				src = name
			case strings.HasSuffix(name, ".csv") && !strings.HasSuffix(name, "-stats.csv"):
				csvs = append(csvs, filepath.Join(dir, name))
			}
		}
		if src == "" || len(csvs) == 0 {
			continue
		}
		id := parseEventName(baseName(src))
		if id.festival != festival {
			continue
		}
		sort.Strings(csvs)
		if cur, ok := latest[id.num]; !ok || stamp > cur.stamp {
			latest[id.num] = eventSource{id: id, csv: csvs[0], stamp: stamp}
		}
	}
	out := make([]eventSource, 0, len(latest))
	for _, s := range latest {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id.num < out[j].id.num })
	return out, nil
}

// reconciliation summarises the timing-system cross-check across a festival's events.
type reconciliation struct {
	checked, events int
	problems        []string
}

// buildFestivalReport writes <festival>-participation-report.csv and .pdf into outRoot and returns the PDF path
// plus any disagreements with the timing system's totals (the report is still written; it says so).
func buildFestivalReport(outRoot, festival string) (string, []string, error) {
	sources, err := latestEvents(outRoot, festival)
	if err != nil {
		return "", nil, err
	}
	if len(sources) == 0 {
		return "", nil, errors.New("no converted events found")
	}
	events := make([]eventStats, 0, len(sources))
	rec := reconciliation{events: len(sources)}
	for _, s := range sources {
		e, err := computeEventStats(s.csv, s.id)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", filepath.Base(s.csv), err)
		}
		checked, problems := e.reconcile()
		if checked {
			rec.checked++
		}
		rec.problems = append(rec.problems, problems...)
		events = append(events, e)
	}
	total := merge(events)
	if err := total.check(); err != nil {
		return "", nil, fmt.Errorf("festival totals: %w", err)
	}

	base := filepath.Join(outRoot, slugify(festival)+"-participation-report")
	if err := writeStatsCSV(base+".csv", append(events, total)...); err != nil {
		return "", nil, fmt.Errorf("write CSV: %w", err)
	}

	var buf bytes.Buffer
	if err := renderReport(&buf, festival, events, total, rec, time.Now()); err != nil {
		return "", nil, fmt.Errorf("render PDF: %w", err)
	}
	if err := checkPDF(buf.Bytes()); err != nil {
		return "", nil, err
	}
	pdf := base + ".pdf"
	tmp := pdf + ".part"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return "", nil, err
	}
	if err := os.Rename(tmp, pdf); err != nil {
		os.Remove(tmp)
		return "", nil, err
	}
	return pdf, rec.problems, nil
}

// checkPDF rejects truncated or empty output before it replaces the previous report.
func checkPDF(b []byte) error {
	tail := b[max(0, len(b)-64):]
	if len(b) < 1024 || !bytes.HasPrefix(b, []byte("%PDF-")) || !bytes.Contains(tail, []byte("%%EOF")) {
		return fmt.Errorf("PDF output looks malformed (%d bytes)", len(b))
	}
	return nil
}
