# resultsparse

Watches a folder for Excel results files, converts them to verified CSV in parallel, and sends a macOS notification when a batch is done.

Design and internals: [ARCHITECTURE.md](ARCHITECTURE.md).

## Requirements

- macOS on an Intel CPU with AVX2 (Haswell or later). The build targets `GOAMD64=v3`.
- Go 1.27 or later
- Xcode command-line tools (`swiftc`, `codesign`) to build the notification helper

## Quick start

```sh
make test       # unit + integration tests (race detector on)
make install    # build, install binary, load LaunchAgent
cp "Report ... v1.xlsx" ~/ResultsDrop/
make logs
```

Output in `~/ResultsDrop/converted/`:

- `<slug>-<yyyymmdd-hhmmss>/` holds `<slug>.csv`, `<slug>-stats.csv` (finisher stats for that event) and the original workbook.
- `<festival>-participation-report.pdf` and `.csv` hold participation charts and tables covering all events of a festival, the figures a grant acquittal asks for. They're rebuilt after each batch. The festival is the part of the filename before ` - N - `, for example `Report Fremantle Running Festival 2026 - 1 - Half v1`.

## Develop without the LaunchAgent

```sh
make uninstall   # stop the background copy first so the two don't race for the same folder
go run . -watch /tmp/drop -log-level debug       # watch mode
go run . -once -watch /tmp/drop                  # convert what's there, then exit
go run . -once path/to/a.xlsx path/to/b.xlsx     # convert specific files
```

`-once` and watch mode both move the source file into the output folder, so test with copies.

## Flags

| Flag | Default | Purpose |
|---|---|---|
| `-watch` | `~/ResultsDrop` | Folder to watch |
| `-out` | `<watch>/converted` | Output root |
| `-workers` | CPU count | Files converted in parallel |
| `-raw` | off | Write stored cell values instead of the values Excel displays |
| `-once` | off | Convert the files present (or the paths given as arguments), then exit |
| `-log-level` | `info` | `debug` \| `info` \| `warn` \| `error` |
| `-notifier` | `~/Applications/ResultsNotifier.app/…` | Notification helper. If it's missing, `osascript` is used and clicking does nothing |

## Make targets

| Target | Does |
|---|---|
| `build` | Builds `bin/resultsparse` |
| `notifier` | Builds and signs `build/ResultsNotifier.app` |
| `test` | Runs `go test -race` |
| `install` | Builds both, installs the helper to `~/Applications`, copies the binary to `~/.local/bin`, writes `~/Library/LaunchAgents/com.wamc.resultsparse.plist` and (re)loads it. Override settings with `WATCH=…` and `LOG_LEVEL=…` |
| `uninstall` | Unloads the agent and removes the binary, plist and helper. Keeps the drop folder and the log |
| `restart` / `status` / `logs` | Manage and inspect the running agent |

## Code map

| File | Responsibility |
|---|---|
| `main.go` | Flags, file-system watcher, job queue, worker pool, shutdown |
| `convert.go` | XLSX → CSV, output naming, putting failed files aside |
| `verify.go` | Reading each CSV back to check it, plus data-quality warnings |
| `notify.go` | Batched notifications, rate-limited alerts, choosing what a click reveals |
| `stats.go` | Finisher stats per event: gender, age bands, average and median age, consistency checks |
| `report.go` | Finding the latest conversion of each event and rebuilding the festival CSV and PDF |
| `pdf.go` | PDF layout and charts |
| `notifier/` | Swift helper app that posts notifications and opens Finder on click |
| `launchd/*.tmpl` | LaunchAgent template filled in by `make install` |

## Troubleshooting

- **Clicking a notification opens Script Editor:** the helper isn't allowed to post, so the `osascript` fallback is being used and the log shows `notifier failed, falling back to osascript`. Turn on **Results Converter** in System Settings → Notifications. If it isn't listed, run `open -W ~/Applications/ResultsNotifier.app --args -authorize` and click Allow. If you dismiss or ignore that prompt, macOS remembers it as "not allowed".
- **No notifications at all:** also allow Script Editor in System Settings → Notifications. It's what the `osascript` fallback shows up as.
- **Agent not running:** run `make status`, then check the log for a `fatal` line. launchd restarts the app at most once every 60 seconds.
- **A file failed:** read `errors.txt` in its `*-failed` folder. Run with `LOG_LEVEL=debug` for per-step timings.
- **Benchmarks vary a lot:** check whether the CPU is being slowed by heat with `pmset -g therm` (look at `CPU_Speed_Limit`).
