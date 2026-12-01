# AGENTS.md

macOS (Intel) Go daemon: watches a folder, converts XLSX to verified CSV, sends a notification. For setup see [README.md](README.md); for design see [ARCHITECTURE.md](ARCHITECTURE.md). Read ARCHITECTURE.md before changing `main.go`, `convert.go`, `verify.go` or `notify.go`.

## Commands

```sh
make notifier              # after editing notifier/*.swift (swiftc + ad-hoc codesign)
make test                  # must pass before you report work as done (race detector on)
go vet ./... && gofmt -l . # gofmt must print nothing
make build                 # darwin/amd64, GOAMD64=v3
```

## Hazards

- **Processing moves the source file.** Both `-once` and watch mode move the input workbook into the output folder. Never point the app at the repo root. Copy files into a temp folder first.
- **The `Report … v1.xlsx` files in the repo root are real race results** with personal data. They're gitignored. Never commit them or copy their contents into the repo.
- **`testdata/*.xlsx` is a synthetic, anonymised fixture** (10 rows, no real names or dates) used by `TestConvertSampleAndDetectTampering`. Changing it means updating the test's expected values. Anything derived from real results must be rebuilt as a new workbook, not edited, because excelize keeps deleted text in the file.
- **An installed copy may be running.** The LaunchAgent `com.wamc.resultsparse` watches `~/ResultsDrop`. Don't drop test files there, and don't run `make install` / `uninstall` unless the user asks.
- **Performance numbers are unreliable.** This i9 slows itself heavily when hot. Check `pmset -g therm` (`CPU_Speed_Limit`) and compare runs only under the same thermal state.

## Invariants (don't break these)

- **Every CSV is verified before it counts as a success.** Writers must feed the same `digest` that `verifyCSV` recomputes. A new output format needs its own read-back check.
- **The drop folder always ends up empty.** Every outcome, failures included, moves the source out, otherwise it gets reprocessed on restart.
- **Failures are visible.** On error the output folder gets a `-failed` suffix and an `errors.txt` file, plus a notification. Problems not tied to a file go through `alert` (rate-limited); fatal errors through `die` (notify, then exit with a non-zero code).
- **Writes are atomic:** write to `.part`, then rename.
- **Output names come only from `slugify`:** `[a-z0-9-]` plus the `20060102-150405` timestamp.
- **Notification text and paths go in as arguments,** to both the helper and `osascript`. Never splice them into the AppleScript source (injection risk).
- **`notify` must never block for long or fail silently.** The helper call has a timeout and falls back to `osascript`, and the helper exits non-zero whenever a post didn't happen.
- **Stats must reconcile.** Every breakdown goes through `eventStats.check()`. Never publish a report that fails it. `reconcile()` also cross-checks the counts against the timing system's own totals. Don't weaken or remove it; a mismatch must stay visible in the notification and the PDF.
- **Participation figures count finishers only.** Relay runners are counted in totals and excluded from age and gender. Changing either definition changes what the client reports to funders, so ask first.
- **Chart colours are the validated set** (`series1`–`series3` in `pdf.go`). Run the dataviz palette validator before adding or reordering colours.
- **Only the event loop touches fsnotify.** Workers don't share state beyond `queued` and `batch`.

## Conventions

- Log with `log/slog` and key/value pairs. Use `Debug` for step timings, `Info` per file or batch, `Warn` for lint findings, `Error` for failures.
- Comments: one short line, only to explain why. No docstrings that restate the code, no changelog narration.
- Use only the standard library plus excelize, fsnotify and go-pdf/fpdf. Ask before adding a dependency.
- Tests go in `*_test.go` and use `t.TempDir()`. Add a test for each new failure mode, as `TestFailedConversionIsQuarantined` does.
- Keep README.md and ARCHITECTURE.md in sync with flags, Make targets and invariants. Neither should repeat the other.
