# Architecture

## Product constraints

1. Sync is automatic in both directions; manual refresh is not part of the normal workflow.
2. Local changes are detected with OS filesystem notifications. A full local scan is reserved for first-time indexing or recovery after lost notifications.
3. Remote changes use a backend change feed when Rclone exposes one. Other remotes are checked automatically with a backend-aware polling interval.
4. A change event must not start a full-tree `rclone bisync`. Events are coalesced and translated into path-level operations.
5. Concurrent edits and delete-versus-update races must preserve recoverable data rather than silently overwrite it.
6. The UI is a status/control surface; it never performs file I/O or blocks on Rclone.
7. Concurrency and proxy behavior are application settings, scoped to the app's own Rclone workers.

## Process boundaries

The desktop application is one Go process with four cooperating components:

- **Desktop shell** — Wails window rendered in the operating system WebView, native tray menu, notifications, and user actions.
- **Sync engine** — task lifecycle, event coalescing, settling checks, conflict decisions, bounded worker pool, retries, and cancellation.
- **Change sources** — recursive local filesystem watcher and remote change feed/poller.
- **Rclone adapter** — uses the user's Rclone configuration and authentication; transfers only affected paths and exposes progress/errors to the engine.
- **Settings and secrets** — task/transfer concurrency and proxy mode; proxy credentials and encrypted-config decryption secrets are retrieved from the OS credential vault, not persisted in ordinary settings.

The UI consumes pushed status snapshots from the engine. It does not poll directories or start a sync command on every raw filesystem event.

## Change pipeline

```text
local OS event ─┐
                ├─> normalize/coalesce ─> settle candidate ─> compare baseline
remote feed/poll┘                                      │
                                                       ├─> upload/download/delete
                                                       └─> preserve conflict + report
```

Raw write notifications are debounced by path. A candidate file is transferred only after its size and modification time stop changing. New directories register watches for their descendants; removed directories release their watches. Watcher overflow or invalidated cursors trigger a recovery reconciliation, not a silent assumption that nothing changed.

Remote polling is not a local disk scan, but it can consume provider API calls and may list many remote objects. Backends with change feeds should use those first. The fallback interval must respect provider rate limits and be visible in task diagnostics; exact remote latency cannot be identical for every Rclone backend.

The current engine uses recursive `fsnotify` watches for local changes and the configured remote poll interval for cloud changes. A successful remote listing is streamed into a bounded batch and committed as one scan epoch; a failed or interrupted listing never infers deletions. Remote scans currently use Rclone's generic recursive listing, so large remotes can incur provider API work until a backend-specific change feed is added. Local tree enumeration runs at task start, after watcher recovery/overflow, and for newly created directories; ordinary file events are processed by relative path.

Directory watch registration/removal runs outside the Windows `fsnotify` event-consumer loop. The Windows backend requires its event loop to continue draining notifications while directory watches are changed; performing `Add` inline can deadlock and silently stop local sync.

`internal/rclone` starts one loopback-only `rclone rcd` process with random RC credentials. The app streams `operations/list` results and uses `operations/stat`, `operations/copyfile`, `operations/deletefile`, and `operations/mkdir`; file contents do not pass through application memory. The integration suite uses a temporary local Rclone backend to verify these methods and the bidirectional engine.

`internal/state` persists task definitions, local and remote scan epochs, per-side baselines, pending paths, retry metadata, claim leases, and last task outcomes in bbolt. Queue revisions ensure that a new filesystem event arriving during an active transfer cannot be acknowledged by the older worker. Claims are released on normal shutdown and recovered on process reopen.

The initial conflict policy leaves the local version in place and downloads a divergent remote version to a deterministic `.conflict-<hash>` sibling name. Normal writes and deletes remain path-level; complete scans only compare metadata and hashes returned by Rclone, while local content hashing is restricted to files involved in a sync decision or transfer.

## Bidirectional state

The engine keeps a durable per-path baseline plus each side's observed state. The baseline is needed to distinguish a deletion from a file that never existed and to identify simultaneous edits. Initial setup therefore needs an explicit policy for divergent pre-existing files. Subsequent operations advance the baseline only after the transfer succeeds.

Conflict policy for the first release: preserve both versions under a deterministic conflict name, report the conflict, and never silently choose a winner. Delete-versus-update follows the same preservation rule. Retries are idempotent and keyed by task plus normalized relative path.

## Concurrency

Concurrency has two independent controls:

- `MaxParallelTasks` limits how many sync tasks the app runs at once. The default is 1 to keep idle and burst resource usage conservative.
- `TransfersPerTask` maps to Rclone's per-command file transfer concurrency. A higher value improves throughput for many independent files but multiplies network and disk activity across active tasks.

The effective upper bound is approximately `MaxParallelTasks × TransfersPerTask`; defaults and advanced settings must show that consequence. Rclone checkers remain separately capped in advanced settings so metadata scans cannot explode just because file transfer concurrency is increased. Queueing is bounded; the UI remains responsive while workers are active.

## Proxy and authentication

Proxy mode is either **follow system proxy** or **custom app proxy**. The resolver produces proxy environment/configuration for each Rclone worker process only; it must not mutate global machine environment or proxy settings. HTTP, HTTPS, and SOCKS5 are supported only through transports that pass integration tests. A custom-proxy connection error fails closed instead of silently falling back to direct access. System mode reads the platform's effective proxy and bypass list; if the OS has no proxy configured, the UI must say that the OS default route may be direct. PAC/WPAD support is a separate platform-specific capability and must be reported clearly if unavailable.

All Rclone network operations, including transfer and automatic remote polling, receive the same resolved proxy settings. The local Rclone control endpoint remains loopback-only and is not sent through an external proxy. Proxy usernames/passwords are stored in the OS credential vault and injected only into the worker environment at launch; URLs, credentials, tokens, and config dumps are always redacted from logs.

Remote authentication is delegated to Rclone. The app discovers Rclone provider types and fields and wraps Rclone's configuration/OAuth flow; it does not reimplement provider OAuth, refresh-token handling, or cloud credential chains. Rclone remains the source of truth for remotes and tokens. Its config file is protected with OS file permissions and may be encrypted using Rclone's built-in config protection, with the decryption secret held in the OS credential vault. Rclone's `obscure` format is not treated as encryption. Backend/provider support is presented based on the installed and tested Rclone version.

For setup, the app should enumerate remotes and provider schemas from Rclone, render common fields in a guided form, and hand OAuth/credential-chain steps back to Rclone. Existing Rclone remotes can be imported. Less common backend options retain an advanced Rclone-config fallback. The initial OAuth browser page uses the user's browser and its own/system proxy; Rclone token exchange, refresh, polling, and file traffic use the app's resolved proxy settings.

## Resource budget

- Watch only configured roots; never scan unrelated folders.
- No one-second recursive local scan loop and no content hashing during idle checks.
- Coalesce bursts and cap concurrent transfers; expose conservative defaults.
- Apply proxy settings only to this app's Rclone workers; never change system proxy settings.
- Stream remote listings and persist compact metadata/cursors rather than retaining file contents.
- Use full local enumeration only for initial indexing or recovery when the OS event cursor is unavailable.
- Close to tray without stopping the engine; explicit Quit stops watchers and cancels workers cleanly.

## Implementation status

The tested sync core includes domain decisions, event coalescing, recursive local watching, stability checks, the Rclone RC adapter, automatic remote polling, bounded path-level transfers, conflict preservation, durable task/queue state, and restart recovery. The integration suite exercises the adapter and bidirectional engine against a temporary local Rclone remote.

The desktop shell does not yet create tasks or start the sync engine. Task setup, Rclone authentication handoff, proxy resolution and settings controls, transfer activity, and engine lifecycle controls remain to be integrated. Provider-native change feeds and broader fault-injection coverage are also follow-up work.
