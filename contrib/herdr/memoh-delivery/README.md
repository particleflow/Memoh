# Native delivery validation package

This is a review/test package, not a production installation. It contains a
finite Herdr plugin executable, manifest, and isolated Windows test executable.
It installs no service, daemon, Memoh runtime or Agent modification.

Version 0.4 writes checkpoint-aware queue record v4. Stop older writers before
updating; v2/v3 records remain readable, but an old executable cannot read a
record after its first v4 write. Active journals compact through a durable
checkpoint without changing payloads, receipt IDs or retry/unknown outcomes.
There is no automatic downgrade or repair of an already-full legacy journal.
See `docs/delivery-active-journal.md` for process-crash and compatibility bounds.

## Unified Windows endpoint: implemented and missing

The transfer helper is an internal component of the Windows execution endpoint.
The intended user experience is one installation/configuration/maintenance flow;
this bundle alone does not implement that flow. It must not be presented as a
complete endpoint installer or require the user to assemble separate services.

| Concern | Present in this component | Remaining endpoint integration |
| --- | --- | --- |
| Dependencies | The prebuilt transfer executable needs no Go/Python runtime. The plugin declares Herdr >= 0.9.5; action paths are relative to its package. Fixture acceptance uses PowerShell. | Memoh Runtime/Herdr configuration, Pi, Node and the Git Bash tools used by the existing execution envelope are external to this bundle. It neither installs nor inventories them. |
| Configuration and data | Herdr supplies config and state paths. The tool reads `transfer.json` and uses the upload token from the active journal. |
| Relative paths | Plugin executables use package-relative paths. File references are relative to the configured source root. The process needs normal OS access to its files. |
| Startup checks | `verify-storage` checks/opens native queue storage. Task launch checks Pi, Node and required Bash utilities. | There is no combined startup health check for all dependencies, plugin installation, device authorization and real HTTPS trust. `probe` reports storage availability and the queue profile. Connectivity requires a separate check. |
| Compatibility | The package records its exact source SHA and hashes. Config, locator and queue versions fail closed. Server uses the current product schema and verifies upload tokens. | The static plugin version is not a negotiated Server/host compatibility matrix. There is no coordinated version selection or automatic upgrade migration. |
| Update/rollback/uninstall | Queue evidence, retained receipts and NAS associations survive process restart. Only durably committed queue payloads are automatically released. | No updater, atomic package switch, rollback coordinator or uninstall ownership manifest is supplied. Replacement must preserve config/state and unresolved evidence; uninstall must never imply deleting producer files or NAS originals. |

The task envelope currently checks `base64`, `cygpath`, `sha256sum`, `wc`, `mkdir`,
`mv`, `rm`, and `rmdir` in its Bash environment. Its Node projector uses built-in
modules. A successful transfer fixture does not establish that this whole
execution environment is installed, version-compatible or healthy. Adding that
coordinated setup belongs to the existing endpoint's packaging/configuration
owner; it does not require a new transfer service or Agent-core modification.

## Run the binary-only acceptance fixture

Obtain the Actions artifact from the reviewed commit. Compare its source SHA
and hashes using the trusted Actions artifact/PR; a checksum file bundled beside
binaries alone is not an authenticity signature. Extract it to a disposable local
NTFS directory. Run `./verify-fixtures.ps1` with normal user permissions. Do not
change execution policy or elevate to get a passing result; report an existing
policy or permissions failure instead. The PC needs no Go compiler or source.

The tests create synthetic files in private temporary directories and loopback
TLS servers. They do not use NAS addresses, real credentials, plugin state,
production ACLs or persistent identities. Expected tests cover actual directory
flush, identity/sharing, process locks and process death,
resumable admission/cancellation, TLS upload/lost response/outbox reconciliation,
and Range/hash download. This does not prove physical power-loss behavior or
validate a real PC/NAS route. Report test names, exit code, OS/filesystem and
bounded failure messages; never send originals, full production logs or secrets.

## Herdr boundary

The manifest uses Herdr v0.9.5's existing argv action mechanism. No startup worker
or timer is registered. `verify-storage` invokes `transferqueue.exe -action probe`:
it validates/initializes its queue only under `HERDR_PLUGIN_STATE_DIR`, requiring
an existing state parent. Its `native-profile-v1` locator binds the
resolved root and legacy quota profile. New upload registration does not require
changing that profile. It never repairs ACLs, changes roots or falls back.

The executable exposes finite `enqueue-result`, `advance`,
`advance-next`, `reconcile`, `inspect`, `cancel`, and `retire` actions. Explicit
job actions select `-delivery <logical-id>`. The manifest's `advance-delivery`
runs `advance-results`: at most 64 existing queue steps on one due job within
two minutes, then exits. It does not poll, schedule,
reset retry budgets, create a business attempt, or run a background service.
The configured native Memoh Runtime/Herdr path can invoke the installed command through its existing command path;
no connector or Agent core change is needed. Input acceptance alone is not a
completion receipt.

## One-time connection checklist (not executed by this package)

1. Approve the Memoh origin and, for HTTPS, its valid hostname/certificate
   trust. The helper accepts HTTPS for any host and plain HTTP only for
   private-network IP literals (RFC 1918 IPv4 or IPv6 unique local); normal
   certificate verification stays mandatory for HTTPS and cannot be disabled.
2. Install the new endpoint package before switching Server, then apply product
   migration 0193 and start Server with `[files].originals_root` configured.
   Server signs each closed file selection and includes its `upload_token` in the
   registration. An unconfigured transfer route returns 503.
3. Install the bundle through the existing Herdr plugin mechanism. Herdr supplies
   `HERDR_PLUGIN_CONFIG_DIR` and `HERDR_PLUGIN_STATE_DIR`. The process needs normal
   operating-system read and write access to the files it uses.
4. Create `transfer.json` from `transfer.example.json` in the config directory.
   The tool sends the record's token with `Memoh-Transfer-Context` and keeps the
   token in the active journal only. Do not put tokens in terminal output or
   model context.
5. For uploads only, configure `source_root` to the producer's approved task
   directory: local NTFS or the existing authorized native SMB UNC location.
   It must not overlap config or queue state. Producers
   close output writers. The closed record supplies a `/`-separated path (`source_ref`)
   relative to `source_root`, declared hash/size/MIME and existing task
   selectors. Downloads publish under the existing queue's retained native
   publication store; no arbitrary overwrite destination is exposed.

`transfer.json` is read on each invocation. Existing eligible records advance
using the current configuration and the token stored at registration. The
source root must still match the task at registration.

## Metadata-first uploads (plugin 0.9)

New upload enqueue persists the existing job identity, expected complete hash,
size and a private logical source reference plus file identity/mtime. It does
not hash/copy file bytes, reserve their aggregate size, or consume a transfer
slot. `registered: true` acknowledges this durable registration; `admitted: true`
still means the block index has been verified and transfer can proceed. This is
an additive CLI status field, not a new Server or phone wire protocol.

The existing finite `advance-results`/`advance` action performs source indexing
and upload. It reads at most 64 MiB per indexing step, resumes the persisted hash
state, and reuses the existing 1 MiB block-proof tree. It writes no second full
source copy. Transfer buffers remain at most 8 MiB, with one worker in the
installed profile. Pending metadata has no aggregate content-byte or file-count
quota. Directory reads are paged; only selected files allocate index scratch.
Actual metadata/index disk exhaustion remains an explicit capacity failure with
records retained. This does not promise unlimited disk or zero indexing cost.

Windows holds the existing validated source handle without write/delete sharing
during each finite call. Reopens verify identity, size and modification time;
block proofs verify bytes even if those attributes were preserved. Source change
or loss records `source_changed`/`source_missing`, keeps the original job/receipt
and index, and never creates a new business attempt or silently changes versions.
User sources are never deleted. NAS durable association permits release of the
queue-owned index/checkpoint and keeps the original queryable receipt.

New registrations use queue record v5. Before rolling back to the older tool,
drain the queue. The older tool reads drained storage and classifies records
registered with upload tokens as blocked by configuration until the current
tool is restored.

The historical 8-job/256 MiB reservation profile and optional
`queue-budget.json` are retained for legacy snapshot policy and unchanged
locator compatibility. They do not limit new upload registration/source size,
download size/backlog, or the cumulative bytes of retained download objects.
Server `[files].max_upload_bytes` defaults to 200 MiB independently; metadata
capacity and task-specific contracts remain separate. Consequently metadata registration is not a claim that 10,000 GiB files
have been transferred or that every three-end product constraint is solved.

The Server still requires the complete hash before Create. Closed producer
metadata already supplies that hash; active indexing verifies it in another
bounded read before networking. Upload then reads requested blocks from the
source. These necessary reads have not been disguised as zero overhead; no BEP
compatibility or embedded Syncthing engine is claimed by this increment.

The Linux scale regression uses 10,000 distinct sparse 1 GiB source files for
metadata only. Smaller cross-platform fixtures cover source changes, cancellation,
worker exclusion, process exit before registration acknowledgement, original-ID
replay, and lost PATCH response without a snapshot. The existing real Server/PG/
CLI process recovery tests retain their hash/receipt/Commit assertions. None of
these tests establishes physical power-loss durability or real PC/NAS bandwidth.

## Producer and finite-command handoff

Enqueue reads **metadata only** from stdin, at most 16 KiB within the two-minute
command budget. The producer supplies a closed version 1 file record, a logical
source reference and the signed per-delivery upload token. The Server verifies
the selection against the original operation, Bot and authenticated device.

Replaying enqueue uses the original metadata and identity. After durable
registration, the endpoint host resumes indexing through `advance-results`. Pending indexing remains
runnable in lifecycle summary. Each call performs bounded work then exits;
the existing host owns when to invoke again. Backoff and unknown outcomes persist in the
queue. `cancel` records intent; subsequent advance reconciles publication/remote
commit and can report that delivery already won. `reconcile` is an explicit
recovery action, not a retry-budget reset. The original create-unknown protocol
fence remains; never guess a new receipt after uncertain creation.

## Bounded task producer and metadata pages

The optional task declaration `artifact: {source_ref, mime}`, or `artifacts` with
1–16 distinct entries in the existing declaration (never both), is available for
`herdr_pi_task` / `pi-json-v1` at `work_dir: "."`. The registered task root must
match the existing authorized `source_root`; a mismatch fails explicitly. Write and
close the declared files before Pi exits. At task closeout, the Server sends one
bounded version 1 closed record per file to `enqueue-result` on stdin through
the authorized execution stream. The record uses the Bot, project, date and
filename as a `/`-separated `source_ref` beneath `source_root`.

The endpoint reads registration data directly on stdin. Replaying the record
reuses the original source version and receipt after durable registration. The
endpoint host advances queued deliveries. NAS `delivery.reference` is available
to the parent task after committed association, separately from Pi completion.

The original Pi `artifact`/`artifacts` declaration and its bounded aggregate
remain compatible and cover that declared page only. Automatic generation and
submission of arbitrarily many Pi result pages is not added here. The authorized
`computer_task_get` query accepts `delivery_after` (empty string for page 1,
then `next_after`) to read the same NAS ledger, at most 16 entries per response.
Use existing exact Commit/Resolve for individual in-flight status. `has_more`
means more currently stored rows, not that all producer output has arrived.
See [the page contract and migration evidence](../../../docs/testing/transfer-ledger-pages.md).

Each file retains one stable delivery ID and closed record. New upload metadata does
not consume the legacy eight-job/256 MiB snapshot reservation. Finite host actions
release only confirmed committed queue scratch; unknown, canceled and blocked
evidence and user sources remain intact. Existing terminal history is still
queryable and has its separately documented storage bounds.
See `docs/delivery-terminal-history.md` for budgets, recovery and rollback bounds.
Each finite host advance selects one due job. Multi-file aggregate `partial`
preserves each committed reference while other files still await delivery. Task
cancellation preserves committed delivery references.

CLI stdout contains bounded phase/offset/association/reference data only. It is
not execution success and does not contain source locations, tokens, file
bytes or full logs. Actual installed Herdr/PC
ownership, HTTPS trust and the real PC/NAS route still require acceptance.
Windows producer tests use a protocol fixture; Linux upload Server/PG and
Windows download publication/PG tests are separate combinations.

Do not install/link or configure this package against production as part of
fixture acceptance. The API fault model and limitations are documented in
`docs/design/windows-native-binding.md` and `docs/design/device-delivery-binding.md`.
CI success is not real UI or human QA. The PR remains draft pending those checks.

## Lifecycle consumer handoff (0.5.0)

The finite `lifecycle-summary` action and `advance-results` expose the exact
`memoh.delivery.lifecycle.v1` decision fields documented in
[delivery-lifecycle-summary](../../../docs/delivery-lifecycle-summary.md).
The unified lifecycle owner is `particleflow/windows-endpoint`; this plugin does
not start a daemon or implement endpoint timers. The summary covers admitted
queue state, not unclosed/unadmitted producer outputs.

The review bundle now has eight members including `SHA256SUMS.json`: it adds
`transferqueue-cli.test.exe` beside the existing component test binary. Its
`TestCLIPathTLSRestartAndLostResponses` runs the real CLI dispatch/stdin/JSON in
fresh processes against a small isolated HTTPS NAS protocol fixture. Trust is
injected only by test code; production accepts no TLS bypass flag. The test does
not establish production Server/PG acceptance or physical power-loss behavior.

The manifest pins every payload hash and source commit. GitHub Actions artifacts
remain expiring review artifacts, not a durable installation/update channel.
Do not silently substitute a new archive for an older pinned consumer hash or
change extraction allowlists without a versioned handoff. Durable distribution
must be reviewed separately; no release or production installation occurs here.

## Terminal history

History holds the complete original terminal record (task/attempt/reference,
receipt and seal), supports original-ID inspect/admission without producer
bytes, and never deletes unknown evidence. It has 256 deterministic buckets,
each capped at 1 MiB framed metadata and 1024 files (filesystem overhead extra).
Bucket exhaustion fails with capacity and preserves the source journal. There
is no automatic history deletion. Downloads use separate publication metadata,
with actual filesystem space governing payload writes.

## Publication metadata

Locator v2's explicit defaults are 64 buckets of at most 128 records, each journal
at most 64 KiB (512 MiB maximum journal metadata plus filesystem/cache overhead).
A full bucket returns capacity and never evicts a proof. Queue Retire does not
delete retained objects. Current writers count their bytes for integrity but do
not impose the old cumulative 256 MiB payload quota. See
`docs/delivery-publication-metadata.md` for historical layout/crash boundaries
and `docs/testing/transfer-native-large-byte-recovery.md` for the default-download
correction. Ownership-based cleanup remains unimplemented. This component does
not perform endpoint installation or upgrades.

## Default download space handling

Download enqueue writes metadata and an empty private part; it neither reserves
the whole file nor allocates a second full copy. Existing workers stream with
64 KiB buffers, checking actual free space in the existing checkpoint window.
Insufficient payload space retains the synced offset and reports the existing
summary fields `state: waiting`, `error_class: capacity`, and `next_due_at`. The
finite host action can retry when due without exhausting network attempts. It
does not delete source, unfinished data, unknown evidence, or published objects.
Actual metadata exhaustion still fails explicitly; physical disk is not unlimited.

No budget change or migration is required for this correction. Default locator
bytes, configured origin, task identity and publication layout stay unchanged.
Update all component writers before downloading beyond an old byte allowance;
older binaries still reject such records/retained objects. Do not mix old/new
writers or delete state to force a downgrade. Component replacement belongs to
the unified endpoint, not an extra per-file user action.
