# Rclone Sync architecture

## Desktop boundary

`main.go` configures Wails, the single-instance lock and close-to-tray behavior. `app.go` binds typed desktop operations, native file dialogs and a limited set of documentation and OAuth destinations. The static frontend under `frontend/dist` renders backend status and never traverses the filesystem. The embedded PNG, the Wails packaging image and the web mark are rendered from `frontend/dist/icon.svg`.

Windows runs the tray on its own locked thread. macOS registers the tray with the existing AppKit event loop and dispatches startup to the main queue. The Go module cache remains immutable. Status updates are coalesced before publishing to the webview and menu, with no idle UI poll.

`internal/desktop` owns the bbolt store, settings, connection wizard, Rclone client and per-task cancellations. A control mutex serializes configuration and lifecycle changes. A separate lock protects short-lived status data, so a blocked OAuth call or download does not block reads. OAuth cancellation can stop the Rclone child while an answer is pending. Removing a task stops its workers before dropping its buckets.

## Configuration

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
5. A worker checks the current source, destination and per-side baseline. Differing edits produce a conflict copy. Downloads are staged next to the destination and rechecked before rename. Deletions recheck both sides. Missing roots, invalid paths and failed configuration lookups stop the corresponding operation.
6. The engine records a new baseline only after successful processing. The queue, task definitions, last outcome, settings and scan indexes survive restart. A limited activity history is held in memory only.

File data moves through Rclone. The application reads local contents for verification of affected paths. The authenticated RC service binds to a random loopback port chosen by the child. Its credentials are supplied in the child environment. No service remains running after the final task stops. Manual transfers use a separate short-lived client with the same network configuration.

## Limits

Remote discovery currently relies on automatic recursive metadata listings. There is no provider-specific push subscription. Generic Rclone control calls cannot offer cross-service transactions, and checks before a write or delete cannot exclude changes made by a third party at the very last instant. Use independent backups. Tests cover real local Rclone operations, a simulated WebDAV server and proxy, credential-free provider questions and state recovery. They do not certify individual cloud accounts.
