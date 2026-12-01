# resultsparse

[![test](https://github.com/michaelbramwell/resultsParse/actions/workflows/test.yml/badge.svg)](https://github.com/michaelbramwell/resultsParse/actions/workflows/test.yml)

Drop Excel results files into a folder. The app:

- converts each one to CSV, several files at a time, and reads each CSV back to verify it;
- rebuilds the festival's participation report (PDF + CSV covering finishers, gender and age);
- sends a macOS notification. Clicking it opens Finder with the output highlighted.

![Notification after a batch](docs/notification.png)

Design and internals: [ARCHITECTURE.md](ARCHITECTURE.md). Rules for AI agents: [AGENTS.md](AGENTS.md).

## Requirements

- macOS on an Intel CPU with AVX2 (Haswell or later). The build targets `GOAMD64=v3`.
- Go 1.27 or later
- Xcode command-line tools (`swiftc`, `codesign`) to build the notification helper

## Quick start

```sh
make test       # unit + end-to-end tests (race detector on)
make install    # first run: macOS asks to allow notifications from "Results Converter". Click Allow
cp "Report ... v1.xlsx" ~/ResultsDrop/
make logs
```

## Output

In `~/ResultsDrop/converted/`:

| Path | Contents |
|---|---|
| `<slug>-<yyyymmdd-hhmmss>/` | `<slug>.csv`, `<slug>-stats.csv` (finisher stats for the event) and the original workbook |
| `<slug>-<yyyymmdd-hhmmss>-failed/` | The original workbook and `errors.txt` |
| `<festival>-participation-report.pdf` / `.csv` | Charts and tables for all events of a festival: the figures a grant acquittal asks for |

- **Naming:** `<slug>` is the filename in lowercase with every run of other characters replaced by `-`.
- **Festival grouping:** the festival is the part of the filename before ` - N - `, for example `Report Fremantle Running Festival 2026 - 1 - Half v1`.
- **When the report updates:** it's rebuilt after each batch from the newest conversion of each event, so a corrected re-drop replaces the earlier figures.
- **Who counts:** the report covers finishers only, and its counts are cross-checked against the timing system's own totals. The result appears in each stats CSV's `timing_check` row and in the PDF's Notes.

## Notifications

| Title | Meaning | Clicking reveals |
|---|---|---|
| Results converted | Every file converted and verified | The CSV (one file), or the new folders and the report (a batch) |
| Results converted with N warning(s) | Converted, with data-quality warnings such as Excel error values (`#N/A`). Details are in the log | Same |
| Participation report needs review | Report counts differ from the timing system's totals. The PDF's Notes say so | Same |
| Results conversion FAILED / Results: N converted, M failed | One or more files failed | `errors.txt` (one file), or the folders (a batch) |
| … ; participation report FAILED | The report couldn't be rebuilt. The previous PDF is kept | Same as above |
| Results watcher problem / Results converter stopped | The watcher or startup failed. Repeats are limited to once every 5 minutes; launchd restarts a stopped app | Nothing |

## Develop without the LaunchAgent

```sh
make uninstall   # stop the background copy first so the two don't race for the same folder
go run . -watch /tmp/drop -log-level debug       # watch mode
go run . -once -watch /tmp/drop                  # convert what's there, then exit
go run . -once path/to/a.xlsx path/to/b.xlsx     # convert specific files
```

Both modes move the source file into the output folder, so test with copies.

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

## Tests and CI

- `make test` runs the unit tests and an end-to-end conversion of the workbook in `testdata/`. That workbook is synthetic and anonymised; real results files contain personal data and are gitignored.
- `.github/workflows/test.yml` runs on every push to `main` and every pull request:
  - on Linux: gofmt, `go vet`, the race-detector tests and the `darwin/amd64` build;
  - on macOS: the Swift helper build.

## Code map

| Path | Responsibility |
|---|---|
| `main.go` | Flags, file-system watcher, job queue, worker pool, shutdown |
| `convert.go` | XLSX → CSV, output naming, putting failed files aside |
| `verify.go` | Reading each CSV back to check it, plus data-quality warnings |
| `notify.go` | Batched notifications, rate-limited alerts, choosing what a click reveals |
| `stats.go` | Finisher stats per event, consistency checks, timing-system cross-check |
| `report.go` | Finding the latest conversion of each event and rebuilding the festival report |
| `pdf.go` | PDF layout and charts |
| `notifier/` | Swift helper app that posts notifications and opens Finder on click |
| `launchd/*.tmpl` | LaunchAgent template filled in by `make install` |
| `testdata/` | Synthetic results workbook used by the tests |

## Troubleshooting

- **Clicking a notification opens Script Editor:** the helper isn't allowed to post, so the `osascript` fallback is being used and the log shows `notifier failed, falling back to osascript`. Turn on **Results Converter** in System Settings → Notifications. If it isn't listed, run `open -W ~/Applications/ResultsNotifier.app --args -authorize` and click Allow. If you dismiss or ignore that prompt, macOS remembers it as "not allowed".
- **No notifications at all:** also allow Script Editor in System Settings → Notifications. It's what the `osascript` fallback shows up as.
- **"Participation report needs review":** look for `timing_check,…,mismatch` rows in the events' `-stats.csv` files, and for `participation figures disagree with timing system` in the log. Each one names the event and both counts.
- **Agent not running:** run `make status`, then check the log for a `fatal` line. launchd restarts the app at most once every 60 seconds.
- **A file failed:** read `errors.txt` in its `*-failed` folder. Run with `LOG_LEVEL=debug` for per-step timings.
- **Benchmarks vary a lot:** check whether the CPU is being slowed by heat with `pmset -g therm` (look at `CPU_Speed_Limit`).
