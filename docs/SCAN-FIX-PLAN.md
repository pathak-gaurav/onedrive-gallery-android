# Scan and phone-to-OneDrive matching: fix plan

Baseline: branch `ios/native-gallery`, commit `8b4f89f` (app 1.10, versionCode 12).

User complaint: "It is not able to scan all the folders and compare them with my local phone photos."

Nothing below has been reproduced against the user's phone or OneDrive. "Confirmed" means confirmed by reading the code. "Hypothesis" needs evidence before it is treated as the cause.

## P0: fix first

### 1. Scan report, so coverage can be checked instead of guessed
- Where: `engine/delta.go`, `engine/engine.go` (`Call`), `WorkService.java`, `app.mjs`, `index.html`.
- Add a "Scan report" screen: folders and files enumerated; photos and videos; files with no checksum; excluded items **listed by name** (shared shortcuts, Personal Vault); last completed scan; last error; per top-level folder counts.
- Add to a photo's detail sheet "Why is this not backed up?": same-size cloud candidates, same-name cloud files with path, size and checksum comparison, and whether the scan was complete.
- No tokens or download URLs in the report.

### 2. Results are held back until verification ends (confirmed)
- Where: `syncDelta` in `delta.go`. `items` is computed for the last delta page but `publishIndexLocked(items, done)` runs only after verification and checksum repair. The last page (the whole change set on an incremental scan) cannot match for that whole time.
- This is a gap left by commit `a6d5202`, which removed the crawl's republish.
- Fix: publish the delta items (complete=false) before verification starts, so found matches appear at once. During verification publish only a union of delta and crawled nodes, never a partial replacement.
- Keep "Missing" reserved for a finished scan.

### 3. Verification crawl is slow, restarts from zero, and resets the counter (confirmed)
- Where: `scanCloudNodes`. One sequential request per folder, no checkpoint, and `scanInfo["files"]` restarts at 0, so the UI count drops and looks stuck.
- Fix: persist the pending-folder queue and crawled nodes; resume after interruption; bounded concurrency (about 4) that honours `Retry-After`; use separate `verifyFiles`/`folders` fields and leave `files` alone.

### 4. One network blip stops the whole scan (confirmed)
- Where: `graph()` in `engine.go`. A transport error returns immediately; only 429 and 503 are retried.
- Fix: retry idempotent GETs and `$batch` with backoff on transport errors and 500/502/503/504/429. Never auto-retry DELETE, upload or create calls. Show "Retrying..." in the UI.

### 5. Phone hash can differ from an identical cloud photo (hypothesis, likely)
- Where: `Gallery.original`/`hash`, the hash branch of `WorkService.compare`.
- The app hashes the original with location metadata (`MediaStore.setRequireOriginal`). Android redacts location for apps or share flows without that permission, typically without changing the file size. A copy uploaded that way has the same size and a different hash, and is reported "Missing".
- First write a device or emulator test that shows the two hashes differ for a geotagged JPEG and MP4.
- If they do: when the original hash has no match but a same-size candidate exists, also hash the redacted stream and match that. Show it as "Backed up (without location)". It must **not** count as verified for phone deletion, because the cloud copy lacks the location data.
- Cache the second hash in a new column, with a real database migration (`onUpgrade` is currently empty).

### 6. Results vanish when the app restarts (confirmed)
- Where: `LiveComparison` and `Gallery.originals` are memory only; the start-up line at the end of `app.mjs` never starts a compare. Reopening the app shows no badges until the user taps Compare.
- Fix: persist per-URI status, keyed by size, modified and generation. Load the library with badges marked "as of <date>" and start an incremental compare automatically.
- Persisted status must never enable deletion or upload without a fresh comparison.

## P1

7. **SHA-1 is ignored** (confirmed). `toItem` reads `sha1Hash`, `match()` compares only QuickXorHash. A cloud file with only SHA-1 ends up "Review". Compute SHA-1 on the phone only for such same-size candidates and match it.
8. **Shared-folder shortcuts are skipped** (confirmed, `skippedScanNode`). If the user's photos live in an added shared folder they are never found. Follow `remoteItem` (its own driveId and itemId) behind a setting. These files are match-only: never offered for duplicate deletion or as an upload target. Check the current OAuth scope covers this; do not widen scopes without asking. Personal Vault stays excluded.
9. **One orphan can fail every scan** (confirmed path, frequency unknown). `validateDelta` errors when a file's parent is not in the cache, and the cache keeps the orphan. Fetch the missing parent; if that fails, list the file in the scan report and finish. Do not report "Missing" for phone files whose size matches an unresolved item.
10. **Checksum repair gives up early** (confirmed). `repairMissingHashes` stops at the first batch error, and `batchGetItems` drops per-item 429 responses. Retry them and continue with later batches.
11. **A dead saved link can wedge scanning** (hypothesis). Only HTTP 410 rebuilds. For a 400/404 on a saved next or delta link, rebuild once.
12. **Hashing blocks matching** (confirmed). `compare()` hashes inline and re-walks every row for every cloud page. Do the cheap match pass first, queue hashing afterwards (smallest first), and re-match only rows that are not already uploaded. Show "Checking originals: X of Y".

## P2 improvements

13. "Possible match" tier: same name plus same capture time or dimensions but different bytes (edited or recompressed copies). Separate badge and filter chip. Never counts as backed up, never deletable as backed up, excluded from default upload.
14. Auto-resume a scan paused by a network error when connectivity returns.
15. Keep the elapsed timer correct across app reopen (take the start time from the job).

## Rules

- Deletion safety does not change: fresh cloud verification of exact bytes, explicit warning for unconfirmed files, Android's own confirmation, OneDrive copies never deleted by phone deletion.
- Write a failing test before each fix where the code is testable.
- One commit per numbered item or closely related group. Do not push.
- Build the APK to check it, but do **not** copy anything to `C:\Users\gaura\OneDrive\Apps\OneDrive-Gallery`. The parent agent reviews before publishing.
- Report any further defect you find: fix it if small and in the scan or match path, otherwise list it.
- Do not claim a hypothesis is the cause without evidence.

## Verification

- Go: `%LOCALAPPDATA%\OneDrive Gallery Build\go\bin\go.exe` in `engine/`: `test ./...`, `test -race .`, `vet ./...`.
- JS: `node --test test_model.mjs test_gallery.mjs`.
- UI: `python qa_ui.py` serves port 56609 (check no stale fixture already holds the port).
- Android: `powershell -ExecutionPolicy Bypass -File build.ps1`. It overwrites `output\`, which is fine.

## Known gaps in this plan

- `PreviewActivity.java`, `PhoneDeletion.java` and the iOS app were not audited.
