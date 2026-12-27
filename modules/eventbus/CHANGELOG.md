# Changelog

Notable changes to `github.com/GoCodeAlone/modular/modules/eventbus/v2` are
documented here using [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Add `NewOwnedModule` and `NewOwnedEngineRouter` for opt-in recovery when a
  custom engine fails to start. The owner cleans up the failed start and stops
  earlier engines in reverse order. `ErrEngineReleasePending` signals that the
  caller must reconcile unresolved cleanup. Existing constructors are unchanged.

## [2.12.1] - 2026-11-16

Dependency-only patch; no eventbus Go source or public API changes compared
with v2.12.0.

### Changed

- Update the indirect `github.com/klauspost/compress` dependency from v1.18.4
  to v1.18.7, incorporated by [PR #146](https://github.com/GoCodeAlone/modular/pull/146).

[2.12.1]: https://github.com/GoCodeAlone/modular/compare/modules/eventbus/v2.12.0...modules/eventbus/v2.12.1
