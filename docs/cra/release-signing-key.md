# Release signing key

**Status:** pre-launch preparation. Not legal advice. Legal review is open.

Release artifacts are signed with Ed25519 using the Go standard library. The
detached signature covers `SHA256SUMS`, which lists the SHA-256 hash of every
uploaded artifact.

## Files

| File | Purpose |
|---|---|
| `docs/cra/release-signing-public-key.pem` | Ed25519 public key in PEM `PUBLIC KEY` format. **Currently a placeholder.** |
| `docs/cra/release-signing-public-key.fingerprint` | Expected fingerprint: `SHA256:<hex>` of the DER SubjectPublicKeyInfo. **Currently to be recorded.** |

The private key is never stored in this repository. The release workflow reads it
from the GitHub secret `CRA_SIGNING_PRIVATE_KEY`.

## Open items before the first release

- **OPEN (business/engineering):** generate an Ed25519 key pair outside the repository.
- **OPEN (business/engineering):** replace `release-signing-public-key.pem` with the public key PEM.
- **OPEN (business/engineering):** record the fingerprint in `release-signing-public-key.fingerprint` (the `cragate verify` output prints it).
- **OPEN (business/engineering):** store the private key only as the GitHub secret `CRA_SIGNING_PRIVATE_KEY`.
- **OPEN (business):** decide the key rotation and revocation process.

Until these items are closed, the release workflow fails at signing or verification.

## Key format

Generate an Ed25519 private key (PKCS#8 PEM) and public key (PKIX PEM) with your
chosen local tool. Do not write either key into this repository. The public key file
must be a single `PUBLIC KEY` PEM block. The secret value is the private key PEM.

## Fingerprint and verification

The fingerprint is `SHA256:` plus the lowercase hex SHA-256 of the DER
SubjectPublicKeyInfo. `cragate verify` prints it and can compare it with the expected
value:

```sh
go run ./cmd/cragate verify \
  -checksums dist/SHA256SUMS \
  -signature dist/SHA256SUMS.sig \
  -public-key docs/cra/release-signing-public-key.pem \
  -fingerprint "$(tr -d '[:space:]' < docs/cra/release-signing-public-key.fingerprint)"
```

A failure means the file changed, the signature is missing or wrong, or the public
key does not match the expected fingerprint. Do not install the release.
