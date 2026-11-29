# File transfer selection and authorization

Server signs each version-one selection for a closed file. It derives the
signing key from the account signing key. The endpoint places the token in
`Authorization` and base64url-encodes the exact selection bytes in
`Memoh-Transfer-Context`.

After signature validation Server reads the native Runtime profile and checks
existing operation, account and Bot permissions, the target fingerprint, attempt,
generation, file reference, receipt and cancellation state. The token stays in
the active journal and is omitted from archived records. Changing the account
signing key invalidates outstanding tokens. The transfer routes are available
when `[files].originals_root` is configured.
