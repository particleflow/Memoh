# Authorized task source and durable queue boundaries

The endpoint reads the current `transfer.json` for each invocation. It checks
that the configured task root matches the declared root when registering the
file. Existing records use their stored upload token and current configuration.

## Existing producer contract

New tasks use `attempts/<attempt>`, `sessions/<session-id>` and
`inputs/<attempt>/<content_hash>` under the task root. Pre-upgrade records and
files stay in place and are read using the original ledger.

| Object/action | Scope and ownership |
| --- | --- |
| Task root | The already authorized execution directory, matching `target.work_dir` and `transfer.source_root`. It can remain writable by the task. No whole-workspace read-only requirement is added. |
| Artifact read | One `source_ref` beneath the pinned `source_root`. Open each `/`-separated directory component through the pinned parent, then open the single ordinary file read-only. Reject hardlinks, reparse points, symlinks, ADS and traversal. The queue still verifies file ID, mtime, complete hash and block proofs. |
| Closed record | At task closeout the Server sends a version 1 record per file to `enqueue-result` on stdin through the authorized execution stream. Bounded decoding verifies the task, `RootHash`, SHA-256, size and result reference before registration. |
| Config/state/queue/publication | Normal operating-system permissions apply. Rooted opening, handle sharing, locking, flushing and identity checks remain in use. A source directory with shared permissions is still rejected as queue storage. |

No second artifact copy, new credential, connection setup, mapped drive, listener
or service is introduced. Source operations use only the invoking OS identity's
current permissions. Unsupported or denied operations fail explicitly. Queue
registration survives loss of the stdin command acknowledgment. New metadata-first jobs still
need the original source to be available and unchanged. Legacy private snapshots
retain their earlier semantics.

## Native filesystem support

Windows sources accept the existing local fixed NTFS task location or a canonical
native SMB UNC location. The opened directory's final path must match the exact
configured root (case-insensitive Windows comparison). A remote handle must
report SMB and must not report an offline-cache substitution. Mapped drives,
device namespaces, junctions and nonmatching canonical locations fail closed.
The adapter neither repairs access nor adds authentication. Source handles deny
write/delete sharing during reads. Each intermediate directory remains pinned
until the file is open.

Linux/macOS use descriptor-relative no-follow opens as an isolated equivalent
for OS-authorized shared source permissions. Queue handle and type checks are
unchanged. Each intermediate directory is checked against the opened directory
identity.

## Endpoint integration and verification boundary

Task submission still declares single filenames. Each closed record carries a
slash-separated relative path of 1–8 segments and at most 240 characters, with up
to 64 characters per segment. The existing configuration pair remains immutable:
`target.work_dir == transfer.source_root`. Preparing a new task pair must preserve
existing queue/config history.

`TestTaskSourceProcessRecovery` uses actual 131109 bytes, independent child
processes and an isolated TLS protocol fixture. It kills the first process after
durable original-ID registration, loses a PATCH acknowledgment and an association
acknowledgment, replays the stdin registration, and checks a single Create, exact
bytes/hash, original receipt/task/binding, preserved source/config and no payload
snapshot. Scope tests reject wrong roots, links, hardlinks and traversal.
Unix tests independently revoke source permissions before a new process and
check blocking before any network call, plus source and queue separation.

`TestWindowsNativeTaskSourceBoundary`, `TestWindowsNativeTaskSourceProcesses`,
`TestWindowsNativeTaskSourceScope` and `TestWindowsNativeTaskSourceRevocation`
are provided for the existing Windows
fixture runner. Cross-compilation is not native execution. Actual Windows NTFS
execution, SMB UNC access/revocation/reconnect and field endpoint
recovery remain the sole onsite writer's acceptance work. No NAS deployment or
field acceptance is implied by cloud results. Web remains the existing NAS media
and result consumer. HarmonyOS remains its existing client contract; neither
client gains access to a PC source path or its private durable queue.
