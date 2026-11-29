# Bounded producer handoff (candidate, disabled until setup)

This increment connects an explicitly declared Pi JSON result to the existing
file queue. It does not install Herdr, change Agent or legacy executor, issue per-file
control keys or start a service. Server signs the closed selection and HTTPS
trust remain the separately approved setup in [device-transfer-setup.md](device-transfer-setup.md).

## Declaration and ownership

`computer_task_submit` accepts either optional `artifact: {source_ref, mime}`
or `artifacts: [{source_ref, mime}, ...]` (1–16 entries, never both), for
`herdr_pi_task` using `pi-json-v1`, with `work_dir: "."`. Each entry selects a
nonempty file; directories and automatic log imports are excluded. The
declaration uses a single filename (letters, digits, underscore, period or
hyphen; Windows devices and case-insensitive duplicates are rejected). The task
must write those declared files and close all writers before it exits. Any
pre-existing declared file prevents Pi from
starting; it is not reused as this task's result.

The operation is allocated before dispatch. Its existing `BatchProgress` stores
versioned, non-secret producer metadata: original operation, Bot, user, session,
target, run, attempt and generation. The deterministic delivery ID uses the
original operation/attempt/generation/source reference, never a new retry ID.
The metadata is not authority; the Server verifies the configured reusable
selection token and rechecks the operation and current grants on requests.

The existing registered execution root and `transfer.json` `source_root`
must denote the same Windows location. A normalized location digest detects
configuration mismatch; it cannot resolve paths or authorize access. There is no
additional root setting or fallback. Existing endpoint state storage owns the
queue and journals. The signed upload token remains in the active journal and is omitted from the archive.

## Finite host actions and recovery

At task closeout, the Server sends one bounded version 1 closed record per
file to `transferqueue -action enqueue-result` on stdin via the authorized
execution stream. Each record carries the original task identity, verified
SHA-256 and size, and a `source_ref` relative to `source_root`. The Server forms
that reference from the Bot, project, date and declared filename with `/`
separators. The endpoint receives registration metadata directly on stdin.
A version 2 plan in the original BatchProgress expands into individual records.

Registration verifies the configured root digest and opens only the named source
under the pinned task root. It persists the original metadata and identity.
Replaying the same record recovers the same job. New uploads index the original
source without copying the artifact to the local queue. See
[task source boundaries](delivery-task-source.md) for the read guards and private
queue checks.

The endpoint host invokes `advance-results` to advance one due job through at
most 64 queue steps within two minutes. The queue preserves backoff, source
identity and original receipt reconciliation across process restarts. Legacy
sealed snapshots retain their source-independent recovery. Task delivery follows
its original execution without resubmitting the business task.

`Result.delivery` is independent of `pi_result`: only an upload entry committed
in the original operation's NAS ledger yields `state: delivered` and `reference`.
Single-file responses keep their existing shape. List declarations return
`files` with stable per-file delivery IDs/states/references and `total`, `delivered`,
`pending` counts (zero counts may be omitted). Aggregate `delivered` requires
every declared file committed; `partial` retains committed references when others
are pending/failed/canceled. Task queries continue finite wakeups while any file
is pending, even when the aggregate is partial. Cancellation can fence pending
files after business completion without retracting committed ones.
Pending validation, ready uploads, a local receipt, or plugin acceptance cannot
yield a delivered reference. A persisted operation cancellation fences every
uncommitted declared upload in the same transaction/revision CAS as reservation
and final scan commit, including after delayed registration. A committed winner stays
queryable; cancellation does not retract it. Completed execution can still
request cancellation of a pending producer delivery. The client receives a
permanent denial for the fenced upload; existing local cancel/retire actions
remain responsible for snapshot cleanup. Bytes already in flight may remain in
NAS staging/retention, but cannot become a committed producer reference. Reference reads retain existing task authorization
and target-fingerprint checks. NAS media retention/pinning is unchanged.

## Explicit limits and remaining integration

- This supports up to sixteen declarations with separate durable receipts.
  Existing `cancel` and `retire` commands retain their reviewed semantics.
- After durable registration, the source identity/hash checks, bounded retries,
  cancellation and association recovery use the existing queue. The Server can
  replay the original stdin record after an uncertain registration.
- The existing snapshot limits remain eight jobs and 256 MiB, with bounded
  journals and one worker. Finite host actions release payloads after committed
  association and retain bounded idempotency metadata. See
  [queue retention](delivery-queue-retention.md).
- Version 1 single-file records remain valid. Each version 2 list in BatchProgress
  expands to these records. Existing migrations 171/172 and their rollback
  restrictions still apply.
- Native Windows queue tests use an HTTPS protocol fixture. Linux integration
  uses the actual Server, device registry, restricted PostgreSQL role and NAS
  handlers. These are separate combinations, not proof of a real Windows PC
  talking to the production NAS. Herdr installation, actual Windows shell file
  ownership, HTTPS certificate trust, human/UI acceptance and production enable
  remain unperformed.
