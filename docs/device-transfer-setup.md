# Native Runtime file-transfer configuration

Set `[files].originals_root` on Server to enable the native file-transfer
routes. With no originals directory configured, Server starts normally and the
transfer routes return 503. The endpoint reads its origin and task root from
`transfer.json` and uses normal operating-system access to its state directory.

Server signs a transfer selection when it registers a closed result. The record
carries `upload_token`. The endpoint uses the token with `Memoh-Transfer-Context`
for the same selection. Server still checks the current task, target identity,
receipt, attempt, generation and delivery permissions. Changing Server's account
signing key invalidates outstanding tokens.

The active journal holds the token. Archived records omit it. An older active
record without a token needs the matching registration from Server before it
can advance. Editing `transfer.json` leaves existing records eligible to use the
current origin and task root. Registration still checks the declared root.

Upgrade the endpoint package first, then apply product migration 0193 and switch
Server. For rollback, run the 0193 down migration before starting the previous
Server, then roll back the endpoint package. Endpoint package rollback requires
zero active and zero due records, confirmed with `lifecycle-summary` before
switching versions.
