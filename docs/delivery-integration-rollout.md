# Generic delivery integration candidate

For handoff/tool failures, first consult the maintained
[compatibility incident register](testing/compatibility-incident-register.md).
The candidate and schema sequence below are historical; use the current
version-specific handoff for deployment, not these older schema numbers.

This candidate combines the reviewed delivery ancestry through
`ddb09be456002ea81466fb1560d1f6b6850b99dd` with cleaned main
`851e8da4284c1f01e7e95f9547b16e7250bf553b` using an ordinary merge.
PRs #31/#34/#39/#41/#42/#44/#46 are ancestors, not replayed cherry-picks.
It retains the main branch's compact Pi completion, explicit diagnostic log
collection, Media cold-scan/Range behavior and removal of specialized image
workflows. It adds no image task routing or new scheduling service.

The combined compact completion and 16-file declaration originally exceeded the
existing Windows launch limit. The fixed Memoh-owned projector is now gzip-packed
in its envelope and decoded by the already required Node built-in `zlib` before
evaluation. Only the build's embedded projector enters this code string; task
input never does. Its source, module identity and worker semantics are unchanged.
The original protocol/fault tests exercise the packed module. This changes no
Agent installation and requires no new host dependency. Source/config identities,
immutable queue snapshots, finite actions and delivery IDs remain unchanged.

## Review and test boundaries

- Core boundary: compare official runtime/contextview using
  `bash scripts/check-agent-core-boundary.sh`; compare all other Agent files to
  the cleaned main parent as well.
- Integrated service tests cover compact results without a log store, delivery
  progress after completion, strict feedback binding and concurrent ledger CAS.
- Original transfer fixtures cover resume, unknown outcomes, cancellation,
  native private handles/locks/publication and bounded retention. New metadata
  errors retain their evidence and do not starve independent valid manifests.
- PostgreSQL fixtures create and drop isolated databases. They exercise the full
  new database migration chain, canonical init alone, and an explicit
  170 -> 171 -> 172 upgrade with preexisting device/operation rows. Upgrade does
  not enroll a credential or alter the existing control token; ledger-erasing
  old writes fail after 171.
- Linux Server/PG upload tests and Windows NTFS HTTPS-fixture tests are distinct.
  Windows Server/PG download-publication tests are also distinct from real
  installed Herdr/PC/NAS acceptance. CI links and the exact candidate/ZIP hashes
  belong in the integration PR.

## Deployment sequence

1. Retain the current database, release configuration and operation ledger.
2. Install the new endpoint package before switching Server.
3. Apply product migration 0193. Set `[files].originals_root` and switch Server.
4. Verify a closed result reaches the delivery ledger. See
   [file-transfer setup](device-transfer-setup.md).

## Recovery boundary

Endpoint package rollback requires zero active and zero due records, confirmed
with `lifecycle-summary` before switching versions. Run the 0193 down migration
before starting the previous Server. Roll back the endpoint package after Server.
Keep queue receipts, operation ledger records and stored originals.
