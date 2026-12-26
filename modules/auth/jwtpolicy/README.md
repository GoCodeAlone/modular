# Opt-in first-party signed token policy

`jwtpolicy.VerifyFirstPartyHS256` is an additive contract for a **new** local
issuer's access and refresh tokens. It is not invoked by Modular's existing
`Service` and does not change its token issuance or validation, accepted
algorithms, or error semantics. External OIDC identities, machine credentials,
and JWT bearer assertions have distinct issuer-specific policies and must not
be passed to this helper indiscriminately.

The caller supplies the trusted key, expected purpose (`Access` or `Refresh`),
positive configured maximum lifetime, optional issuer/audience expectations,
nonnegative leeway no greater than the smaller of five minutes and maximum
lifetime, and clock. The caller is responsible for selecting an appropriately
strong key and correct issuer/audience boundaries. Empty
issuer/audience do not enable those checks. A successful result includes only
signature-verified claims. The result is not resource authorization: callers
must still establish subject identity, scope and revocation status.

The new profile limits compact tokens to 16 KiB and requires a well-formed
UTF-8 claims object without duplicate top-level names, and present positive
integral decimal NumericDates `iat` and `exp` (optional `nbf` obeys the same
numeric rule when present). Dates use UTC seconds through 9999-12-31 23:59:59;
fractions, exponent notation, strings, null, zero, and out-of-range values are
refused before conversion. Parsed signed numeric claims retain `json.Number`;
there is no float64 rounding. `exp` must follow `iat`, total lifetime may not
exceed `MaxLifetime`, `iat`/`nbf` cannot be later than `now + Leeway`, `nbf`
must precede `exp`, and expiration is exclusive at `exp + Leeway`. Leeway
cannot exceed either five minutes or maximum lifetime and does not extend the
allowed issued duration.

`ErrInvalidPolicy`, `ErrMalformed`, `ErrInvalidToken`, `ErrExpired`,
`ErrNotYetValid`, `ErrPurpose`, and `ErrLifetime` are redacted error classes.
Malformed compact input may fail before its signature is checked; no refusal
returns claims. A successful result requires the actual JWT signature check
using HS256 and the independently supplied key.

Adoption requires a separate compatibility decision and migration. Existing
first-party issuers that mint integral timestamps and explicit purposes can be
qualified against this profile. Existing fractional timestamps, untyped
Workflow access tokens, HMAC method variants, and external identities must not
be silently reinterpreted. Do not turn on this policy globally or create an
indefinite missing-expiration exemption. Test real issuing and consuming routes,
choose a finite old-token reissue/cutoff policy, and document any behavior
change before switching the caller.

The verifier itself does not guard mint callers from overriding registered
claims. New first-party mint callers may opt in to
`CopyFirstPartyCustomClaims` before merging caller attributes with independently
chosen issuer claims. It returns a shallow top-level map copy or the redacted
`ErrReservedClaim`; it refuses the exact names and case-folded aliases of
`iss`, `sub`, `aud`, `exp`, `nbf`, `iat`, `jti`, `type`, `user_id`, and
`counter` regardless of value or whether a given issuer emits them. A nil map
is accepted. Values must not be mutated concurrently with issuance; nested
values are not copied. Ordinary identity attributes such as email, roles and
permissions still require trusted caller authority, not merely this name guard.

Modular offers an opt-in concrete `Service.GenerateTokenWithProtectedClaims`
that applies the guard before the existing signer, without changing the
`AuthService` interface or direct legacy `GenerateToken` behavior. The
internal `RefreshToken` output path applies it to the fixed stored-user
email, roles and permissions. This does not change accepted legacy refresh
inputs, lifetime settings or the response contract.
This guard is not full strict-profile issuance: configured lifetimes and
other legacy signing behavior remain unchanged. Verify compatibility with the
strict profile separately before switching a consumer. External identity,
M2M and other token profiles retain their independent policy.
