# Developing filecompare

## Exact rules

- Keep the original when `original <= new × (1 + threshold/100)`, otherwise keep the new file. The default threshold is 15.
- The match key is the path relative to the folder, minus the extension, lower-cased.
- Default extensions: `.mkv .mp4 .m4v .avi .mov .webm .ts .m2ts .mts .wmv .flv .mpg .mpeg .vob .ogv .3gp`.
- Winners are moved with a rename when Output is on the same drive. Otherwise they are copied to `.<name>.filecompare-partial`, renamed into place (keeping the modification time), size-checked against the source, and only then is the source removed. A cancelled or failed copy removes its own temp file and leaves the source in place. If the source can't be removed, the outcome is `copied` and both copies remain.
- On a rerun, a file whose partner is gone but whose name is already in Output is reported as `already_in_output`.
- The Output folder can't be the same as, inside, or contain either source folder (symlinks are resolved first).
- Settings are stored in `<user config dir>/filecompare/settings.json`. `FILECOMPARE_CONFIG_DIR` overrides it, and the old `av1compare` folder is still read if it's there.

## Architecture

- `engine/` does all the work: scanning, the 15% rule, moving, the summary and the HTML/CSV reports. It knows nothing about any UI. `engine.Run` reports progress as plain `engine.Event` values (file started, bytes copied, file finished) and stops cleanly when its `context` is cancelled.
- `engine/encode.go` and `engine/probe.go` run ffmpeg/ffprobe for `filecompare encode`: probe, take samples, search the CRF against a VMAF target (interpolating from the scores so far, with bisection as a fallback), then encode to a hidden `.<name>.filecompare-partial` file that is renamed into place. Progress comes out as `engine.EncodeEvent` values, like `engine.Event` for moves. Each finished encode is re-probed (`verifyEncode`) before it is renamed into place. `engine/batch.go` holds the batch grouping, `.filecompare-batch` overrides and the CRF cache; `engine/presets.go` is `compare-presets`. Tests use `internal/fakeff`, a fake ffmpeg that each test package builds once in `TestMain`, plus a few real-ffmpeg tests that need the ffmpeg from `mise.toml` (CI sets `FILECOMPARE_REQUIRE_FFMPEG=1` so they can't skip there).
- `internal/safety` holds the pieces that protect files and know nothing about comparing or encoding: `Lock` (a `.filecompare.lock` per folder, never waits, takes over a dead process's lock on the same host), `FreeSpace`/`SameDrive`, `HashFile`, and `RunLog`. The run log is one JSONL file per run that is the run log, the move log and the crash journal at once: `Event` writes decisions/scores/errors, `Step` writes a file change (started → copied with SHA-256 → done/abandoned) and fsyncs it, and `PendingSteps` finds steps that a crashed run (a log with no `end` line) left unfinished. `engine.Run` locks all three folders, recovers pending moves (`recoverMoves`), checks space, then moves; cross-drive copies are hashed while copying and read back before the source is removed.
- `internal/testenv.LongTempDir`, called from the `tui` tests' `TestMain`, points the temp folder at a nested one on Linux and macOS so test paths are as long as on Windows CI. Screens that show paths then wrap on Linux too, and layout bugs that only long paths show fail on pull requests instead of in the release's Windows run.
- `internal/fftools` decides which ffmpeg/ffprobe to run (`Resolve`: `--ffmpeg`/`--ffprobe`, else the copy filecompare installed in its data folder, else `PATH`). `engine.CheckTools` errors match `engine.ErrTools`, and the CLI and app print `fftools.FixHint()` under them. `filecompare setup-ffmpeg` (`cmd/filecompare/setup.go`) installs a build with `fftools.Install`: download (or `--from`), SHA-256 check against `internal/fftools/pins.go`, extract ffmpeg/ffprobe/LICENSE, verify with `engine.CheckTools` + `engine.CheckVMAF`, then mark it installed. **When you bump the BtbN tag in `mise.toml`, update `pins.go` too**; a test fails if they differ. macOS pins come from ffmpeg.martin-riedl.de (one zip each for ffmpeg and ffprobe). **Actions → ffmpeg-pins → Run workflow** prints the hashes for both sources and runs the macOS arm64 build; then run **setup-ffmpeg** with macOS ticked. Tests point `FILECOMPARE_DATA_DIR` at a temp folder and serve fake archives from `httptest`.
- `engine/telemetry.go` appends every encode's and estimate's records (`run`, `file`, `try`, `estimate`) to `New/.filecompare-telemetry.jsonl`. `RunEncode` and `EstimateEncode` write it themselves, so every front end gets it. The timings come from `EncodeJob.SearchTime`/`SampleEncodeTime`/`FullEncodeTime`/`CheckTime` and `EncodeJob.Stages`, and the per-sample scores from `EncodeEvent.Samples`. `engine/dashboard.go` reads it back (`AnalyzeTelemetry`, which is pure and tested on hand-made records) and renders `filecompare-dashboard.html` as one offline page with inline SVG charts (`WriteDashboard`, also `filecompare dashboard NEW`). Its chart colours are the first three slots of a CVD-validated palette, checked on the report's dark surface.
- `engine/pause.go` pauses an encode: askers (app, `filecompare pause`, the served dashboard) write `PauseFile` in New, the run polls it (between files in `RunEncode`, before each ffmpeg in `runFFmpegIn`) and writes `PausedFile` while paused. A pause now freezes the full encode and the check with SIGSTOP (`suspend_unix.go`; not on Windows). Timers use `since(ctx, start)`, which leaves out paused time; use it, not `time.Since`, for any time recorded during an encode. `internal/notify` shows the desktop notification.
- `engine/queue.go` is the encoding queue: whole folders, each with the `EncodeOptions` it was added with, in `queue/queue.json` beside the settings (`settings.DefaultQueue`). Every change is a read-modify-write under a short lock file (`queue.json.lock`), so the app, `filecompare queue` and the served dashboard can all add at once. One runner at a time holds the queue folder's `safety.Lock` ("filecompare queue"), `Claim`s the first waiting folder, encodes it with `RunEncode` and `Finish`es it; a stopped folder goes back to waiting, and one left running by a dead runner is put back to waiting by the next read. `Queue.RunQueue` is that loop for the command line (`cmd/filecompare/queue.go`); the app (`tui/queue.go`) does the same steps between its encode screens.
- `engine/only.go` limits an encode to some files: `EncodeOptions.Only` holds names and patterns, applied to the scan by `BuildEncodePlan`, so the command line, the app and the queue share it. `EncodePlan.Pick` turns the app's ticks into exact entries (`OnlyFile`).
- `tui/encode.go` is the encode screen (`e` on the preview), driven by `engine.EncodeEvent`; `tui/picks.go` is its file list with the ticks.
- `tui/` is the Bubble Tea terminal UI. It only calls the engine's public API, so it can be swapped for another front end (e.g. a desktop UI) without touching the engine.
- `cmd/filecompare/` picks the UI or the command line.

```go
plan, err := engine.BuildPlan("original", "new", "output", engine.DefaultOptions()) // scan and decide
log, err := engine.OpenRunLog(plan, "output", false, time.Now(), version)            // the run's JSONL log
err = engine.Run(ctx, plan, engine.RunOptions{Log: log, OnEvent: func(e engine.Event) { /* update your UI */ }})
_ = engine.CloseRunLog(log, plan, err)
html, csv, err := engine.WriteReports(plan, "output", time.Now())
```

## Development

The toolchain is pinned in [`mise.toml`](mise.toml), so nothing needs to be installed system-wide, which suits immutable systems like Fedora Atomic. Go's caches are also kept inside the project (`.cache/`).

```sh
curl https://mise.run | sh      # installs mise into ~/.local/bin (one time)
mise trust && mise install      # fetches the pinned Go and golangci-lint into mise's own folder
mise run check                  # format check, vet, lint and tests (what CI runs)
mise run run                    # open the terminal UI
mise run build                  # binary for this machine in dist/
mise run snapshot               # release archives for every platform in dist/ (not published)
```

Everything is pure Go with `CGO_ENABLED=0`: no C compiler or system libraries are needed. CI installs the same versions from `mise.toml` and runs `mise run check`, with the race detector as a parallel job (see CI below).

### Docs and recordings

The README stays short (install, quick start, features); every key, option and rule lives in [`docs/guide.md`](docs/guide.md). The README's GIFs and screenshots in `docs/images/` are recorded with [vhs](https://github.com/charmbracelet/vhs) from the scripts in `docs/demo/` (`compare.tape`, `encode.tape`), against a fake library of sparse files that `docs/demo/setup.sh` creates in `/tmp/filecompare-demo`. After changing the app's screens, re-record them:

```sh
mise run demo    # needs ttyd on PATH and Chrome/Chromium; vhs itself runs through Go
```

## Releasing

Releases are built by [GoReleaser](https://goreleaser.com) (pinned in `mise.toml`, config in `.goreleaser.yaml`). To publish one, either:

- **One click:** on GitHub go to **Actions → release → Run workflow**, enter a version such as `0.2.0`, and run it from `main`; or
- **By tag:** `git tag v0.2.0 && git push origin v0.2.0`.

The `release` workflow first runs the full checks on **Linux and Windows** in parallel. Only if both pass does it create the tag (for the button) and publish: binaries for Linux/macOS/Windows on amd64 and arm64 with the version stamped in (`filecompare --version`), `.tar.gz` archives (`.zip` for Windows), checksums, and a changelog of the merged pull requests. macOS isn't part of the release gate, because its runners are slow and cost 10× the minutes. Its binaries are still built and published, and you can test it on demand (below).

## CI

To save GitHub Actions minutes, pull requests and pushes to `main` run the checks on **Linux only**, plus a snapshot release build that runs alongside them. Windows also runs before every release. macOS and Windows both run on demand via **Actions → tests → Run workflow**. Go's module and build caches and the mise tools (Go, golangci-lint, ffmpeg) are cached between runs. The snapshot build and the release share one Go build cache for all six targets: only `main` saves it, and only when `go.sum` or `mise.toml` change, so it stays a single entry (about 240 MB) in the repo's 10 GB cache. The workflows themselves are checked with actionlint (`mise run lint-workflows`, part of Linux CI). The race detector runs on Linux only, as a separate job in parallel with the tests. Lint also runs on Linux only: `mise run lint-windows` (part of `mise run check`) lints the Windows build with `GOOS=windows`, so Windows and macOS jobs only run the tests. Windows jobs turn off Defender's real-time scanning first, which otherwise slows every build and every program the tests start. Pull requests are merged once Linux CI is green. Changes that only touch docs (`*.md`, `docs/`, `LICENSE`) skip the tests entirely (`paths-ignore` in `tests.yml`); since no status check is required on `main`, such pull requests can be merged straight away. Releases also run `setup-ffmpeg.yml`: the real `filecompare setup-ffmpeg` download on Linux and Windows and a short real encode with it (also runnable via **Actions → setup-ffmpeg → Run workflow**, e.g. after bumping the pin).
