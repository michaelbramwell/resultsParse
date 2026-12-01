package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
)

type app struct {
	outRoot string
	raw     bool
	jobs    chan string
	queued  sync.Map
	batch   *batch
}

func main() {
	home, _ := os.UserHomeDir()
	watchDir := flag.String("watch", filepath.Join(home, "ResultsDrop"), "folder to watch for Excel files")
	outRoot := flag.String("out", "", "where dated output folders go (default <watch>/converted)")
	workers := flag.Int("workers", runtime.NumCPU(), "files converted in parallel")
	raw := flag.Bool("raw", false, "write raw cell values instead of Excel-formatted text")
	once := flag.Bool("once", false, "convert files already in the folder (or given as args) and exit")
	logLevel := flag.String("log-level", "info", "debug, info, warn or error")
	flag.StringVar(&notifierPath, "notifier", filepath.Join(home, "Applications/ResultsNotifier.app/Contents/MacOS/ResultsNotifier"), "notification helper; osascript is used if missing")
	flag.Parse()

	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*logLevel)); err != nil {
		die("bad -log-level", err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))

	if *outRoot == "" {
		*outRoot = filepath.Join(*watchDir, "converted")
	}
	for _, d := range []string{*watchDir, *outRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			die("cannot create folder "+d, err)
		}
	}

	a := &app{
		outRoot: *outRoot,
		raw:     *raw,
		jobs:    make(chan string, 4096),
		batch:   &batch{quiet: 1500 * time.Millisecond, manual: *once},
	}
	a.batch.report = func(rs []result) []reportResult { return rebuildReports(a.outRoot, rs) }

	var wg sync.WaitGroup
	for range max(*workers, 1) {
		wg.Go(a.worker)
	}

	if *once {
		paths := flag.Args()
		if len(paths) == 0 {
			paths = scan(*watchDir)
		}
		for _, p := range paths {
			a.enqueue(p)
		}
		close(a.jobs)
		wg.Wait()
		a.batch.flush()
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	w, err := fsnotify.NewWatcher()
	if err != nil {
		die("cannot start file watcher", err)
	}
	defer w.Close()
	if err := w.Add(*watchDir); err != nil {
		die("cannot watch "+*watchDir, err)
	}
	slog.Info("watching", "dir", *watchDir, "out", *outRoot, "workers", *workers, "pid", os.Getpid())

	// catch anything dropped while we weren't running
	for _, p := range scan(*watchDir) {
		a.enqueue(p)
	}

	for {
		select {
		case <-ctx.Done():
			slog.Info("shutting down, finishing in-flight files")
			close(a.jobs)
			wg.Wait()
			a.batch.flush()
			return
		case ev, ok := <-w.Events:
			if !ok {
				die("file watcher stopped unexpectedly", nil)
			}
			slog.Debug("fs event", "op", ev.Op.String(), "path", ev.Name)
			if ev.Name == *watchDir && ev.Has(fsnotify.Remove|fsnotify.Rename) {
				// exit non-zero so launchd restarts us and the folder is recreated
				die("drop folder was removed or renamed: "+*watchDir, nil)
			}
			if ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write) {
				a.enqueue(ev.Name)
			}
		case err, ok := <-w.Errors:
			if !ok {
				die("file watcher stopped unexpectedly", nil)
			}
			slog.Error("watch error", "err", err)
			alert("watch", "Results watcher problem", err.Error())
		}
	}
}

// die logs, notifies, and exits non-zero (launchd restarts after ThrottleInterval).
func die(msg string, err error) {
	if err != nil {
		msg = fmt.Sprintf("%s: %v", msg, err)
	}
	slog.Error("fatal", "err", msg)
	notify("Results converter stopped", msg)
	os.Exit(1)
}

func scan(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Error("scan failed", "dir", dir, "err", err)
		alert("scan", "Results watcher problem", fmt.Sprintf("cannot read %s: %v", dir, err))
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// enqueue dedupes the burst of Create/Write events a single copy produces.
func (a *app) enqueue(path string) {
	if !isCandidate(path) {
		slog.Debug("ignored", "path", path)
		return
	}
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return
	}
	if _, loaded := a.queued.LoadOrStore(path, struct{}{}); loaded {
		return
	}
	slog.Debug("queued", "path", path)
	a.batch.begin()
	a.jobs <- path
}

func (a *app) worker() {
	for path := range a.jobs {
		a.process(path)
	}
}

func (a *app) process(path string) {
	defer a.queued.Delete(path)
	name := filepath.Base(path)

	t := time.Now()
	if err := waitStable(path, 2*time.Minute); err != nil {
		if os.IsNotExist(err) {
			slog.Debug("vanished before processing", "file", name)
			a.batch.skip()
			return
		}
		slog.Error("file never settled", "file", name, "err", err)
		a.batch.done(result{src: path, err: err})
		return
	}
	slog.Debug("file settled", "file", name, "waited", time.Since(t))

	r := convertFile(path, a.outRoot, a.raw)
	if r.err != nil {
		slog.Error("conversion failed", "file", name, "out", r.outDir, "err", r.err, "took", r.took)
	} else {
		slog.Info("converted", "file", name, "out", r.outDir, "rows", r.rows, "warnings", len(r.warnings), "took", r.took.Round(time.Millisecond))
	}
	a.batch.done(r)
}
