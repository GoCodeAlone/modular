# Changelog

## [Unreleased]

### Added

- `NewFirstPartyIssuer` can issue and verify access and refresh tokens with
  explicit audiences and lifetimes, a dedicated HS256 key and a snapshot
  user store. Existing service and refresh behavior remains unchanged.
- `NewSnapshotMemoryUserStore` explicitly opts in to detached in-memory user
  ownership, bounded typed metadata copying and atomic exact-email uniqueness
  on updates. `NewModuleWithSnapshotUserStore` explicitly retains that selected
  store through the module lifecycle. Legacy v1 constructor/default behavior
  remains unchanged. See
  the README for the migration contract and limitations.
