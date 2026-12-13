# Rclone Sync architecture

## Desktop boundary

`main.go` configures Wails, the single-instance lock and close-to-tray behavior. `app.go` binds typed desktop operations, native file dialogs and a limited set of documentation and OAuth destinations. The static frontend under `frontend/dist` renders backend status and never traverses the filesystem. The embedded PNG, the Wails packaging image and the web mark are rendered from `frontend/dist/icon.svg`.

Windows runs the tray on its own locked thread. macOS registers the tray with the existing AppKit event loop and dispatches startup to the main queue. The Go module cache remains immutable. Status updates are coalesced before publishing to the webview and menu, with no idle UI poll.

`internal/desktop` owns the bbolt store, settings, connection wizard, Rclone client and per-task cancellations. A control mutex serializes configuration and lifecycle changes. A separate lock protects short-lived status data, so a blocked OAuth call or download does not block reads. OAuth cancellation can stop the Rclone child while an answer is pending. Removing a task stops its workers before dropping its buckets.

## Configuration

`internal/autostart` manages the optional per-user login item separately from sync settings. It reads the OS entry on demand and verifies writes. Windows uses the [current user Run key](https://learn.microsoft.com/en-us/windows/win32/setupapi/run-and-runonce-registry-keys). macOS loads a [per-user launch agent](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/CreatingLaunchdJobs.html) once at login. Only the login invocation carries `--autostart`, so a subsequent manual launch reopens the main window.

`internal/config` validates paths and concurrency, resolves platform proxies and supplies the same route to the HTTP installer and child-process environments. The resolver never changes machine settings. Stored proxy credentials are accessed through the platform keychain and referenced by an opaque identifier. Proxy changes restart existing workers. System proxy discovery runs at startup, reconfiguration or an explicit detection request.

`internal/rclone` pins installer archive checksums, limits downloads and extraction, and accepts one named executable. Program detection uses the selected path or a managed installation, common platform paths and PATH. The application lists remote names and types without dumping their configuration into the webview.

Rclone owns the [configuration protocol](https://rclone.org/rc/#config-create-create-the-config-for-a-remote). New connections use the full non-interactive question flow. Continuations post results over authenticated loopback RC. The state token stays in Go. A private staging directory alongside the selected config is used until the sequence finishes. The original content is checked again before replacing it. Existing sync processes stop during this workflow. A cancelled or timed-out session discards staging data.

For a nonempty answer marked `IsPassword`, the wizard calls [core/obscure](https://rclone.org/rc/#core-obscure-obscures-a-string-passed-in) once before submitting `opt.result`. The full configuration state machine writes the result directly to the staged file. An option marked only `Sensitive` keeps its original value. Hidden defaults remain server-side. The UI receives a fixed diagnostic selected from the Rclone error category. Error payloads may include request arguments, so they stay out of status and history.

Connection removal shares the same staging and conflict checks. The desktop service rejects stale selections, linked tasks and active manual transfers. The Rclone adapter checks named references, calls `config/delete` on the staged copy and independently reloads the list before committing. Only the selected file-backed entry may disappear. Deleting the last entry can legitimately produce an empty configuration file.

## Synchronization

1. The engine starts one recursive local watcher and one remote poller per enabled task. Drafts and paused tasks do not start workers. A shared channel limits the number of concurrently processing tasks and manual file transfers.
2. The local watcher offloads registration and removal of directory watches from the event loop. Burst events are coalesced by path. A newly watched subtree is enumerated after registration. Startup and watcher recovery rebuild local metadata. Ordinary writes touch the affected path.
3. Rclone listings are decoded in batches of 256. For remote files, the listing requests hashes only when the backend advertises inexpensive hashing. A digest per batch allows unchanged batches to retain their persisted epochs. Reconciliation runs only on changed batches, a different batch count or an updated baseline. An interrupted response invalidates the reusable epochs. Only complete listings may enqueue missing paths.
4. Workers wait for a signal or a retry timestamp. A claim belongs to a single worker. Updates to a claimed path retain the lease and advance its revision. The original worker releases the newer event instead of acknowledging it. On reopening the database, abandoned claims are cleared.
5. A worker checks the current file on each side against the last successful pair. Local file IDs and change stamps select candidates during recovery. A matching digest means the bytes are unchanged even if the modification time differs. A single content edit wins regardless of its recorded date. Only two divergent edits or an initial mismatch use the file modification times, with local priority for a tie. Single-sided files are copied unless the missing peer was previously synchronized and the survivor is unchanged. Folder dates never participate.
6. A remote deletion needs a successful listing, a missing index entry, an accessible root and independent file checks. Missing local files are checked again before cloud deletion. Each local root has a persisted directory identity. Downloads use a temporary file in the destination directory, verify size and available hashes, and recheck the destination before replacement. Only temporary transfers are excluded. Legacy conflict copies have independent file histories and follow the same merge and deletion rules as other files.

Confirmed transfers and their baseline changes share a bbolt transaction. A confirmed deletion also prunes just that path from the two snapshot buckets. A per-path revision prevents an older scan from writing it back. If a later scheduled list includes that name, an independent stat distinguishes a stale listing from a recreation even when a cached batch digest is unchanged. Only a completed scan can retire the matching revision. New local writes during a worker claim stay queued.

An accepted cloud deletion awaiting confirmation uses per-file checks with backoff. A disagreement that requires a full listing sleeps until the task completes its next scheduled scan. Neither wait is recorded as a failure. The local activity log retains the latest 5,000 entries across restarts. A monotonic sequence orders events and provides exclusive cursors for older pages. The activity view fetches 50 rows per page. Routine tray and status updates read only a short recent list.
7. The engine records a new baseline only after successful processing. The queue, task definitions, last outcome, settings and scan indexes survive restart. A limited activity history is held in memory only.

Each device runs its own engine, Rclone process, watcher, polling schedule and database. The shared cloud folder is the exchange point. No device registry, cloud-side database or peer-to-peer connection is required. File timestamps are compared in Unix nanoseconds using the timestamp exposed by the backend. [The merge rules](sync-rules.md) describe precision limits and offline cases.

The queue, watcher, and baselines use native names with slash-separated components. File operations translate at the RC boundary with [Rclone's platform encoder](https://pkg.go.dev/github.com/rclone/rclone@v1.76.1/lib/encoder). Local filesystem roots keep their volumes. Configured remote roots are already Rclone specs. A failed round trip stops that operation. An invalid listing cannot authorize a deletion. The first database open after upgrading discards only pairs whose old literal keys would now point to different objects and wakes affected retries.

File data moves through Rclone. The application reads local contents for verification of affected paths. The authenticated RC service binds to a random loopback port chosen by the child. Its credentials are supplied in the child environment. No service remains running after the final task stops. Manual transfers use a separate short-lived client with the same network configuration.

## Limits

Remote discovery currently relies on automatic recursive metadata listings. There is no provider-specific push subscription. Generic Rclone control calls cannot offer cross-service transactions, and checks before a write or delete cannot exclude changes made by a third party at the very last instant. Use independent backups. Tests cover real local Rclone operations, a simulated WebDAV server and proxy, credential-free provider questions and state recovery. They do not certify individual cloud accounts.
