# Architecture

## Overview

```mermaid
graph LR
    U(["User / Finder"]) -->|"drop .xlsx"| D[("~/ResultsDrop")]
    D -->|"fsnotify Create/Write"| L["Event loop"]
    S["Startup scan"] --> Q
    L --> Q{{"enqueue: filter + dedupe"}}
    Q -->|"jobs chan"| W1["worker 1"]
    Q --> W2["worker 2"]
    Q --> Wn["worker N"]
    W1 --> C["convertFile"]
    W2 --> C
    Wn --> C
    C -->|"ok"| O[("converted/slug-ts/")]
    C -->|"error"| F[("converted/slug-ts-failed/")]
    C --> B["batch"]
    B -->|"rebuild touched festivals"| R["participation report"]
    R --> P[("converted/festival-participation-report.pdf + .csv")]
    B -->|"ResultsNotifier.app"| N(["Notification"])
    N -.->|"click"| FD(["Finder, item highlighted"])
    LA["launchd agent, KeepAlive"] -.->|"runs"| L
```

- **One event-loop goroutine** reads file-system events and enqueues file paths. It never does any conversion itself.
- **Worker pool:** `-workers` goroutines (default: number of CPUs) take paths from a buffered channel. The parallelism is across files; each file is converted on a single core.
- **Dedupe:** a `sync.Map` of queued paths swallows the burst of events that a single copy produces. The entry is removed when the worker finishes with that path.

## Per-file pipeline

```mermaid
sequenceDiagram
    participant W as worker
    participant FS as filesystem
    participant X as excelize
    participant V as verifyCSV
    W->>FS: waitStable (size+mtime unchanged over 300 ms)
    W->>FS: mkdir slug-ts (adds -2, -3 on name clash)
    W->>X: OpenFile
    loop each sheet
        X-->>W: rows (streamed)
        W->>FS: write .csv.part, hash every field
        W->>FS: rename .part to .csv
        W->>V: re-read CSV, compare with what was written
        V-->>W: warnings, error
    end
    alt any error or panic
        W->>FS: rename dir to -failed, write errors.txt
    end
    W->>FS: move source workbook into dir
```

- Output names come from `slugify`: accents are stripped, everything else that isn't ASCII `[a-z0-9]` becomes `-`, and runs of `-` collapse into one. A workbook with several sheets gets `<slug>-<sheet>.csv` per sheet.
- Every line is padded to the declared range width (for example `A1:FZ77` gives 182 columns). If a row turns out wider, which happens with files from non-Excel tools that declare only `A1`, the sheet is written again at the real width.
- `.part` + rename means a half-written CSV is never visible under its final name.
- The source file is always moved out of the drop folder, success or failure, so it is never picked up twice.

## Verification

While writing, the worker records a fingerprint `{rows, width, nonEmpty, crc32c}`. `verifyCSV` re-parses the file from disk with `encoding/csv`, requiring every line to have exactly `width` fields, and must arrive at the same fingerprint. The CRC is computed over each field followed by a separator byte (`0x1f`) and each line followed by another (`0x1e`), so moving characters from one field to the next changes it.

| Check | Result |
|---|---|
| Parse error or wrong field count | error |
| Invalid UTF-8, NUL byte | error |
| Row count, non-empty cell count or checksum differs | error |
| Excel error values (`#N/A`, `#REF!`, …) | warning |
| Duplicate or blank header names, no data rows | warning |

Errors fail the file. Warnings are logged and counted in the notification.

## Participation report

The figures a client needs for a grant acquittal (their report back to the funder): finishers, gender and age.

```mermaid
graph LR
    C["verified event CSV"] -->|"computeEventStats"| S["eventStats + check"]
    S --> E[("slug-stats.csv")]
    O[("converted/*/")] -->|"latestEvents: newest per festival + event no."| L["event CSVs"]
    L --> S2["eventStats x N"]
    S2 --> M["merge + check"]
    M --> FC[("festival-participation-report.csv")]
    M --> PDF["renderReport"]
    PDF -->|"checkPDF"| FP[("festival-participation-report.pdf")]
```

- **Data source:** stats are computed from the verified CSV, never from the workbook directly.
- **Identity:** `Report <festival> - <n> - <event> vN` gives the festival and the event number. The newest conversion of each event number wins, so a corrected re-drop replaces the earlier figures instead of being added twice. `-failed` folders are ignored.
- **Who counts:** only finishers, rows whose `Finish Status` is `Finished`.
  - Rows with `Category` = `Team of N` are relay teams. They add N runners to the totals but are excluded from age and gender, because member details aren't recorded.
  - Ages outside 1–100 count as "not recorded".
- **Consistency check:** `check()` requires every breakdown (gender, age bands, gender × age) to add back up to the finisher count, both per event and for the merged total. A mismatch fails the report rather than publishing wrong figures.
- **Timing-system cross-check:** `reconcile()` compares the finisher count with the `Pos/Count` denominators, and each gender (by the file's own label) with its `Gender Pos/Count` denominators. Relay teams are compared as teams.
  - The result is a `timing_check` row in each stats CSV (`match`, `mismatch` or `not available`) and a line in the PDF's Notes.
  - A mismatch doesn't block the report, because the figures may still be right. Instead the notification says the report needs review, and the PDF says to check it before use.
- **When it runs:** rebuilds happen once per batch at flush time, guarded by `reportMu`. The PDF is built in memory, checked by `checkPDF`, then written via `.part` + rename. A failed rebuild keeps the previous PDF, and the notification says it failed.
- **Charts** follow the dataviz method:
  - forms: ranked bars for finishers, 100% stacked bars for gender, columns for age bands and a population pyramid for gender by age;
  - colours: blue, orange and aqua, run through the palette validator for all pairs;
  - a table beside every chart, because the PDF is static and has no hover.

## Notifications

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Active: begin (sets start time)
    Active --> Active: begin / done (active > 0)
    Active --> Quiet: last done (active == 0)
    Quiet --> Active: begin within 1.5 s
    Quiet --> Idle: 1.5 s quiet, flush and notify
```

- **Per-file results** are grouped into batches. A burst of drops produces one notification, whose duration runs from the first `begin` to the last `done`. A generation counter stops a timer that has gone stale from flushing.
- **Problems not tied to a file** (watch errors, scan errors) go through `alert`, which is rate-limited to one notification per key every 5 minutes.
- **Click to reveal:** the Swift helper `ResultsNotifier.app` posts the notification with a list of paths attached. On click, macOS relaunches the helper, which highlights those paths in Finder.
  - One file: its CSV, or its `errors.txt` if it failed.
  - A batch: its output folders, so everything shows in one Finder window.
  - Alerts: nothing.

  If the helper is missing or not allowed to post, `notify` falls back to `osascript`, which can't do anything on click.
- **Fatal errors** (`die`) log, notify, then exit with a non-zero code. launchd restarts the app after `ThrottleInterval` (60 s), which also prevents a stream of crash notifications.

```mermaid
sequenceDiagram
    participant G as resultsparse
    participant H as ResultsNotifier.app
    participant NC as Notification Center
    participant F as Finder
    G->>H: -title -message -open PATH... (30 s timeout)
    H->>NC: post, paths stored in userInfo
    H-->>G: exit 0, or exit 1 (Go falls back to osascript)
    Note over H: exits after posting
    NC->>H: user clicks, macOS relaunches the helper
    H->>F: activateFileViewerSelecting(paths)
```

## Lifecycle

| Event | Behaviour |
|---|---|
| Login or `make install` | launchd starts the binary. It creates the folders, starts watching, then scans the folder for files dropped while it was down |
| SIGTERM (`bootout`, logout) | Stops taking new work, drains the jobs channel, finishes files in progress, sends the final notification |
| Drop folder deleted or renamed | `die`. launchd restarts the app and the folder is recreated |
| Panic inside a conversion | Recovered. The file is put in a `-failed` folder and the stack trace goes to the log |

## Design decisions

- **Pure-Go PDF (`go-pdf/fpdf`):** charts are drawn as vector shapes, need no browser or font files, and render the same in CI on Linux.
- **Go:** a single static binary, cheap goroutines, and CSV and CRC support in the standard library. The only outside dependencies are excelize (reading Excel files) and fsnotify (watching the folder).
- **Values as displayed:** CSV cells match what Excel shows, as Excel's own "Save as CSV" does. `-raw` gives the stored values instead.
- **`GOAMD64=v3`:** targets this Mac's i9. The CRC32C uses the CPU's SSE4.2 instruction.
- **A separate notification helper:** the click-action API (`UserNotifications`) only works from a signed `.app` bundle, and the daemon is a plain binary that launchd runs. Ad-hoc signing is enough on this machine.
- **`ProcessType=Interactive`:** stops launchd from throttling the app as a background job.
- **The drop folder lives in `~`:** macOS restricts background access to Desktop, Documents and Downloads, so the agent would need extra permissions there.

## Limits

- No geographic breakdown: the results files have no postcode, suburb or state column.

- One large file is limited to one core. Profiling shows the time is split between `encoding/xml` and excelize's per-cell number formatting.
- Legacy `.xls` files are rejected.
- The log file is never rotated.
