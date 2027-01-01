# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed
- A Kuwait number without 965 gets a clear message: add 965 in front.

## [0.8.0] - 2027-01-01

### Changed
- One API call takes up to 500 numbers, before 200. A longer list is split into groups of 500.
- The list of error codes matches the API documentation: ERR005 and ERR034 are gone.

### Fixed
- Bug fixes.
## [0.7.0] - 2026-12-30

### Added
- `UNKNOWN_OUTCOME` result when a send may have reached kwtSMS but the answer was lost. Check your account before you send again.
- `SendWithRef`: an optional client reference, so a repeated call does not send the same message twice. The same reference with other content returns `REFERENCE_REUSED` and sends nothing. A call with a reference and more than 200 numbers is refused. A panic during a send keeps the reference as unknown.
- `SendResult.Errors` lists the failed batches of a send to more than 200 numbers.

### Changed
- A send no longer follows a redirect, so a message is never posted twice. A redirect reply returns `UNKNOWN_OUTCOME`.
- Message cleaning keeps text such as "1 < 2", and phone numbers with digits other than 0-9, Arabic or Persian are refused.

### Fixed
- Bug fixes.

## [0.6.1] - 2026-12-24

### Changed
- The client writes a log file only when you give it a path. If you want a log, use a full path outside any web folder. A path that you already set in `KWTSMS_LOG_FILE` stays in use. Delete any `kwtsms.log` that an older version left in your project folder.

## [0.6.0] - 2026-12-20

### Added
- Error codes ERR034, ERR035, ERR036, ERR037 (HTTPS required).
- KWTSMS_TEST_MODE also accepts true, yes and on (any case).

### Changed
- Breaking: credit values keep decimals: `PointsCharged` in `SendResult` and `BulkSendResult` is now `float64` (was `int`).
- Credit values use the exact decimal values when the API sends them.

### Fixed
- Bug fixes.

## [0.5.0] - 2026-11-06

### Added

- Client identifies itself with name and version; `WithAppName` option.

### Changed

- `SendWithRetry()` retry options updated.

## [0.4.1] - 2026-10-29

### Changed
- The repository moved to the kwtSMS GitHub organization. The module path is now `github.com/kwtsms/kwtsms-go`; update your imports.

## [0.4.0] - 2026-03-13

### Added

- Country-specific phone validation.
- Trunk prefix handling in phone normalization.
- Secrets scanning workflow.

### Removed

- Built-in CLI, moved to [kwtsms-cli](https://github.com/kwtsms/kwtsms-cli).

### Fixed

- Bug fixes.

[0.4.0]: https://github.com/kwtsms/kwtsms-go/releases/tag/v0.4.0

## [0.3.0] - 2026-03-07

### Added

- `WithHTTPClient` option.
- Enhanced setup wizard.
- Bulk send integration tests.
- Raw API example.

### Changed

- `LoadEnvFile` exported.

## [0.2.0] - 2026-03-06

### Added

- Production OTP example.
- Complete README.

### Changed

- Placeholder credentials now use the `go_` prefix.

## [0.1.0] - 2026-03-06

### Added

- `KwtSMS` client with `New()` and `FromEnv()` constructors
- `Verify()`, `Balance()`, `Send()`, `SendMulti()`, `SendWithRetry()`, `Validate()`, `SenderIDs()`, `Coverage()`, `Status()` and `DLR()`
- Bulk send with automatic batching
- Phone and message utilities
- Error code map with developer-friendly messages
- JSONL logging
- `.env` file parser
- CLI with setup wizard
- Unit, mocked and integration tests
- GitHub Actions CI
- Five runnable examples

[0.3.0]: https://github.com/kwtsms/kwtsms-go/releases/tag/v0.3.0
[0.2.0]: https://github.com/kwtsms/kwtsms-go/releases/tag/v0.2.0
[0.1.0]: https://github.com/kwtsms/kwtsms-go/releases/tag/v0.1.0
