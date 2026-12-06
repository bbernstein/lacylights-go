# CLAUDE.md

This file provides guidance to Claude Code when working with code in this repository.

## Project Overview

LacyLights Go is the backend server for the LacyLights theatrical lighting control system. It provides a GraphQL API for managing fixtures, scenes, cue lists, and real-time DMX output via Art-Net protocol.

**Role in LacyLights Ecosystem:**
- Primary backend API consumed by lacylights-fe (frontend) and lacylights-mcp (AI integration)
- Owns the GraphQL schema that defines all API contracts
- Handles all DMX/Art-Net output to physical lighting fixtures
- Manages SQLite database for persistent storage

## Development Commands

### Building
```bash
make build                    # Build the server binary
make build-all                # Build for all platforms (linux/darwin, amd64/arm64)
go build ./cmd/server         # Direct Go build
```

### Testing
```bash
make test                     # Run all tests
make test-coverage            # Run tests with coverage report
go test -v ./...              # Run tests directly
ARTNET_ENABLED=false go test ./...  # Run tests without Art-Net
```

### Linting
```bash
make lint                     # Run golangci-lint
golangci-lint run             # Direct lint command
```

### Code Generation
```bash
make generate                 # Generate GraphQL resolver code
go generate ./...             # Direct generate command
```

**Important:** After modifying `internal/graphql/schema/schema.graphql`, always run `make generate` to update resolver stubs.

## Architecture

### Package Structure

```
lacylights-go/
├── cmd/server/               # Main application entry point
├── internal/
│   ├── config/               # Configuration via environment variables
│   ├── database/             # SQLite database layer with migrations
│   │   ├── models/           # Domain models and business logic
│   │   └── repositories/     # Database access layer
│   ├── graphql/              # GraphQL schema, resolvers, generated code
│   │   ├── schema/           # GraphQL schema definition (source of truth)
│   │   ├── resolvers/        # Resolver implementations
│   │   └── generated/        # Auto-generated GraphQL code
│   └── services/             # Business logic services
│       ├── fade/             # Fade engine for smooth transitions
│       ├── dmx/              # DMX output management
│       ├── ofl/              # Open Fixture Library integration
│       └── playback/         # Cue playback engine
├── pkg/
│   └── artnet/               # Art-Net protocol implementation for DMX
└── test/                     # Integration and end-to-end tests
```

### Key Technologies

- **GraphQL**: gqlgen for type-safe GraphQL API
- **Database**: SQLite with custom ORM layer
- **Art-Net**: UDP-based DMX protocol (port 6454)
- **WebSocket**: Real-time subscriptions for live updates

## Important Patterns

### GraphQL Schema
The GraphQL schema at `internal/graphql/schema/schema.graphql` is the **source of truth** for API contracts. When making schema changes:
1. Edit `internal/graphql/schema/schema.graphql`
2. Run `make generate`
3. Implement new resolvers in `internal/graphql/resolvers/`
4. Update any affected types in `internal/database/models/`

### Database Operations
- All database access goes through `internal/database/`
- Use transactions for multi-step operations
- Database schema is managed via GORM AutoMigrate (in server startup and test setup code), not separate migration files

### Foreign-Key Enforcement (startup)
- `prepareDatabase` (`cmd/server/database_startup.go`) connects with foreign keys OFF, runs
  `runSchemaMigrations`, then `loadOFLThenRepairOrphans`, then `migrations.EnforceForeignKeys`
  (backup, normalization to the 44 canonical FKs, violation cleanup), and finally reconnects with
  `foreign_keys(1)`.
- Every AutoMigrate, table rebuild and DROP TABLE must run on the FK-off connection, before the
  `foreign_keys(1)` reconnect (with FKs on, DROP TABLE would fire ON DELETE CASCADE). There are two
  such places: `runSchemaMigrations` (AutoMigrate and schema migrations) and
  `migrations.NormalizeForeignKeys` inside `EnforceForeignKeys` (the 12-step FK rebuild). Both refuse
  to run with foreign keys on.
- `runSchemaMigrations` ends with `migrations.EnsureForeignKeyIndexes`, which indexes every canonical
  child column that has no index (`idx_<table>_<column>`), so FK checks on parent deletes do not scan.
- The FK step never stops startup: any failure or unresolved violation boots FK-off with a WARNING.
- A boot that changes data first writes `<db dir>/backups/<db>.pre-fk-<UTC>.bak` (0600, folder 0700);
  the newest `KeepBackups` (3) are kept.
- Every connection uses `_txlock=immediate`, so every transaction takes the write lock at BEGIN.
  Use plain reads, not transactions, for read-only work. The one exception is `anyRepairable` in the
  startup FK step: its temporary taint table must stay on one connection, and nothing else uses the
  database yet.

### Error Handling
- Return structured GraphQL errors for client-facing issues
- Log internal errors with context
- Use `fmt.Errorf("context: %w", err)` for error wrapping

### Authentication Gate
When auth is on, `AuthGate` denies every GraphQL root field by default. When auth is off, it does
nothing. The code is in `internal/graphql/resolvers/auth_gate.go`. `newGraphQLServer` in
`cmd/server/main.go` installs it.
- **Rule**: a root field of `Query`, `Mutation` or `Subscription` runs only if one of these is true.
  Otherwise it returns `ErrNotAuthenticated` (`not authenticated`) and the resolver does not run.
  1. The caller has an identity: a JWT session or an approved device (`middleware.IsAuthenticated`).
  2. The field is in `preAuthRootFields`. Clients call these before login.
  3. The field is in `directLoopbackRootFields` and the request comes straight from a program on this
     host (`middleware.IsDirectLoopback`: a loopback remote IP, and no proxy or `Origin` headers).
     The Raspberry Pi's Wi-Fi recovery and health scripts need this.
  4. The name starts with `__`. Introspection stays open because the schema is public.
- **Lists**: `preAuthRootFields` and `directLoopbackRootFields` are maps in `auth_gate.go`. A third
  map there, `authOnlyNestedFields`, names the nested fields that also need an identity:
  `UserGroup.members`, `UserGroup.projects` and `UserGroup.devices`.
- **Limits of the direct-loopback check**: it is weaker than an identity. A reverse proxy on the same
  host must add at least one of the headers in `indirectRequestHeaders` (the LacyLights nginx and Caddy
  setups do). A browser on the host sends no `Origin` on many GET requests, such as same-origin
  requests and page loads, even ones another site starts. Add a field to `directLoopbackRootFields`
  only if it is safe with both limits.
- **New root fields** are denied to unauthenticated callers until they are added to one of the two
  lists. `TestAuthGate_EveryRootFieldIsClassified` fails until each new field also has a line in
  `internal/graphql/resolvers/testdata/auth_gate_root_fields.txt`, normally `authenticated`. Open a
  field only if a client needs it before login, and then change the map and that line together.
- **Resolvers still do their own access checks** (project, group, admin). The gate replaces none of them.
- **Host-wide settings are admin-only** when auth is on: `updateFadeUpdateRate`, `setArtNetEnabled`,
  `connectWiFi`, `disconnectWiFi`, `setWiFiEnabled`, `forgetWiFiNetwork`, `stopAPMode` and
  `resetAPTimeout` call `requireAdmin`. `startAPMode` uses `requireAdminOrDirectLoopback`
  (`server_settings_auth.go`): an admin, or a direct-loopback caller (the Pi's recovery scripts). Do not
  give the loopback exception to any other mutation. Live output on the shared rig (`setChannelValue`,
  `fadeToBlack`, `setGrandMaster`) is deliberately not admin-only. No Wi-Fi read is covered by this
  rule: the queries `wifiStatus`, `wifiNetworks`, `savedWifiNetworks`, `wifiMode`, `apConfig` and
  `apClients`, and the subscriptions `wifiStatusUpdated` and `wifiModeChanged` (go#164).
  Tests: `server_settings_admin_test.go`.
  Wi-Fi/AP tests must install the stub executor (`useStubWiFi`) first.
- **Why a `FieldInterceptor`** and not `AroundRootFields`: gqlgen's generated `_Subscription` never
  calls root-field interceptors, so subscriptions would not be checked. The gate matches the schema
  field name, never the alias.

### Fade Engine
The fade engine (`internal/services/fade/`) handles smooth DMX transitions:
- Supports per-channel fade behavior (fade vs. snap)
- Configurable update rate (default 60Hz)
- Handles concurrent scene activations

### Fixture Definition Sources
- `FixtureDefinition.Source` is one of USER, GDTF, OFL, BUILTIN, EOS, SYNTHESIZED
  (`models.FixtureSource*`), plus `SourceID` / `SourceVersion` / `SourceHash` /
  `SourcePayload`. Manufacturer + model are unique per source, not globally.
- Lookups by manufacturer/model go through `FixtureRepository.FindDefinitionsByManufacturerModel`,
  ordered by the `fixture_source_precedence` setting (default USER > GDTF > OFL > BUILTIN >
  EOS > SYNTHESIZED). `setFixtureSourcePrecedence` is admin-only and only affects future matching.
  A database error reading the setting is returned to the caller; an invalid stored value is
  logged and the default order is used. Test DBs that import projects must migrate `models.Setting`.
- Startup: `migrations.BackfillFixtureSources` classifies pre-source rows once (settings flag
  `fixture_source_backfill`), then `ofl.ReclassifyLegacyImportsFromBundle` moves hashless legacy
  OFL rows to OFL when their channels match the embedded bundle (flag `ofl_legacy_source_backfill`).
  `migrations.RepairOrphanedFixtureDefinitions` runs on every start and relinks or rehydrates instances whose definition is missing.
  It runs after the OFL first-run import (`loadOFLThenRepairOrphans` in `cmd/server`), so an empty
  library is imported before orphans are matched; if that import is needed but fails or adds no rows,
  the repair waits for a later start (stubs would make the table non-empty and stop the import from being retried).
  With `OFL_IMPORT_ENABLED=false` there is no first-run import, so the repair always runs, even on an empty table.
  It is the one deliberate exception to the precedence rule above: the orphans it repairs were left
  by the old OFL replace/update code, so its manufacturer/model relink ranks OFL rows first, then a
  row with the instance's mode, and only then the `fixture_source_precedence` order (validated the
  same way, so an invalid stored value means the default order, while a database error reading it
  rolls the repair back and is logged). It uses raw SQL because
  `migrations` cannot import `repositories`.
- Definition mutation auth (auth enabled only): create/bulkCreate/importOFLFixture (incl. replace)/importGdtfFixtures
  require authentication (user or approved device); update/bulkUpdate/delete/bulkDelete/triggerOFLImport/cancelOFLImport
  and setFixtureSourcePrecedence require admin. updateSetting/updateRepository/updateAllRepositories are admin-only;
  importProject MERGE requires access to targetProjectId (or authentication when it is omitted).

### Device Fingerprint Visibility
- `Device.fingerprint` is a field resolver (`visibleDeviceFingerprint`). System admins and the device itself
  get the real value; everyone else gets `********`. With auth off the real value is returned.
  Do not remove `fingerprint: resolver: true` from `gqlgen.yml`.

### Eos ASCII Import/Export
- Parser/mapper: `internal/services/import_eos/`
- Writer: `internal/services/export_eos/`
- GraphQL surface: `importProjectFromEos` mutation, `projectExportEos` query
  (the `exportProjectToEos` mutation is deprecated in favour of the query)
- Real-world test fixture: `internal/services/import_eos/testdata/golden_otbpa.asc`
  (an in-repo copy of "OTBPA DRESS TUES" used by the round-trip and golden tests)
- Lossy LacyLights→ASCII concepts (Look Boards, per-channel fade behaviors,
  synthesized fixture definitions) round-trip via a `$$ LACYLIGHTS:`
  comment-sidecar block at end-of-file. EOS itself ignores those comments.
- Effects, partitions, magic sheets, action triggers, curves, submasters
  are skipped on import and surface as structured `EosWarning` records.
- Writer is **deterministic**: the same input produces byte-identical output
  (verified by `TestExport_Deterministic`).
- `EosImportOptionsInput`: provide either `newProjectName` (create) or
  `targetProjectId` (append) — they are mutually exclusive and the resolver
  returns an error if both are set.

### GDTF Fixture Import
- Package: `internal/services/gdtf/` (design: `../docs/plans/2026-10-15-gdtf-import-design.md`)
- GraphQL: `importGdtfFixtures(files: [GdtfFileInput!]!, options)` takes description.xml
  strings (clients unzip the `.gdtf`); each file is its own transaction and gets a status
  CREATED / UPDATED / UNCHANGED / SKIPPED / FAILED.
- `ExtractDescriptions` reads `.gdtf` or `.zip` (nested ≤ 2) in memory with per-entry limits and a
  per-call budget (`MaxTotalFiles`, `MaxTotalDescriptionBytes`, `MaxTotalInflatedBytes`).
- The mutation requires authentication (`requireAuthenticated`) and accepts at most 200 files /
  128 MB of descriptions per request (imports are serialized); `setFixtureSourcePrecedence`
  requires an admin. Mode expansion is capped at `maxModeInstances` channel instances.
- Definitions are `source = GDTF`, `source_id` = upper-cased FixtureTypeID. Re-import updates
  in place (same ID and RefID); `onExisting: SKIP` keeps the old one.
- GDTF 1.2 supported; 1.1 and 1.3+ import with a warning; 1.0 is rejected.
- Multi-break modes become one mode per break, "<Mode> (Break N)".
- Tests use synthetic `testdata/*.xml` only. Never add GDTF Share or manufacturer files.

### Data Export (CSV / XLSX)
- Package: `internal/services/export_tables/` (Go package `exporttables`)
- Table registry (`tables.go`, `tables_detail.go`): each table has an ID matching
  the `DataExportTable` GraphQL enum, a label, filename slug, scope
  (`none | project | look | cueList | lookBoard`) and columns. Add new list
  exports by registering a table there.
- `Service.Build` validates scope and checks that `scopeId` belongs to the project.
  `Table.RequiresScopeID()` drives both `ErrScopeRequired` and the
  `DataExportTableInfo.scopeRequired` field clients read, so set `ScopeOptional`
  (not a client-side rule) when a scoped table can be exported without a `scopeId`.
- Writers: `EncodeCSV` (UTF-8 BOM, formula-injection escaping of string cells) and
  `EncodeXLSX` (excelize; bold frozen header, typed numbers, unique ≤31-char sheet names).
- GraphQL surface (Queries, read-only): `dataExportTables`, `exportDataTable`,
  `exportDataWorkbook` in `internal/graphql/resolvers/data_export_resolvers.go`.
- Workbooks contain project tables only (scoped tables and `FIXTURE_LIBRARY` are rejected).
- Size limits are **opt-in** (LacyLights is mainly in-house; large projects must export, fast).
  `Service.MaxRows`, `MaxCells` and `MaxBytes` default to 0 = unlimited, and the pre-build COUNT
  estimates (`RowCounter`) only run when `MaxRows` is set. `MaxExport*` constants are suggested
  values for a restricted deployment such as a public demo. Over a configured limit returns
  `ErrTooManyRows` / `ErrTooLarge`.
- The limits are set from `EXPORT_MAX_ROWS`, `EXPORT_MAX_CELLS` and `EXPORT_MAX_BYTES` at startup
  (`config.Load` → `Resolver.SetExportLimits`); unset/0 = unlimited. `EXPORT_MAX_BYTES` also caps
  whole-project JSON and Eos exports (`checkProjectExportSize`). See README "Export limits".
- XLSX sheets wider than 16,384 columns (Excel's limit) return `ErrTooLarge`; CSV has no such limit.
- At most `MaxConcurrentExports` exports build/encode at once (`Service.Acquire`).
- Batch `IN ?` lookups are chunked (`chunkIDs`, 500 IDs) to stay under SQLite's bind-variable limit.
- Row builders must batch lookups (`CountFixturesByLookIDs`, `FindDefinitionsByIDs`, ...)
  rather than querying once per row.

### Project Export Queries
- Exports are read-only, so they are Queries: `projectExport`, `projectExportQLC`,
  `projectExportEos`. Imports stay Mutations.
- The old `exportProject`, `exportProjectToQLC`, `exportProjectToEos` Mutations are
  `@deprecated` and share the same implementation
  (`internal/graphql/resolvers/project_export_helpers.go`). Remove them once all
  clients (fe, mcp, test, Mac/RPi bundled frontends) use the Queries.

## Testing Guidelines

- Unit tests alongside code: `foo_test.go` next to `foo.go`
- Integration tests in `test/` directory
- Set `ARTNET_ENABLED=false` for CI environments
- Use table-driven tests for comprehensive coverage
- Mock external dependencies (Art-Net, time)

## CI/CD

| Workflow | File | Purpose |
|----------|------|---------|
| CI | `ci.yml` | Tests, lint, build on PRs and main pushes |
| Release | `release.yml` | Manual workflow for creating releases |
| OFL Refresh | `refresh-ofl.yml` | Update Open Fixture Library data |

## Configuration

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `4000` | HTTP server port |
| `ENV` | `development` | Environment (development/production/integration/e2e) |
| `DATABASE_URL` | (see below) | SQLite database path (defaults based on ENV) |
| `ARTNET_ENABLED` | `true` | Enable Art-Net DMX output |
| `ARTNET_PORT` | `6454` | Art-Net UDP port |
| `ARTNET_BROADCAST` | `""` | Broadcast address for Art-Net |
| `DMX_UNIVERSE_COUNT` | `4` | Number of DMX universes |
| `DMX_REFRESH_RATE` | `60` | DMX refresh rate (Hz) |
| `FADE_UPDATE_RATE` | `60` | Fade engine update rate (Hz). Saved on first boot; after that a saved `fade_update_rate_hz` setting wins over this variable (a warning is logged if they differ) |
| `CORS_ORIGIN` | `http://localhost:3000` | Allowed CORS origin |
| `CORS_ALLOW_ALL` | `false` | Allow all CORS origins (E2E testing only) |
| `OFL_IMPORT_ENABLED` | `true` | Auto-import OFL fixtures on startup |
| `OFL_CACHE_PATH` | `./.ofl-cache` | Path to the OFL fixture cache directory |
| `NON_INTERACTIVE` | `false` | Disable interactive prompts (CI/Docker) |
| `AUTH_ENABLED` | `false` | Enable authentication (default: false for easy onboarding); when true, GraphQL root fields require authentication except a short pre-auth list |
| `AUTH_ALLOW_REGISTRATION` | `true` | Only matters when `AUTH_ENABLED=true` (with auth off, `register` always fails with "authentication is not enabled"). Allow self sign-up through `Mutation.register` (unset or empty means `true`); `false` (or an unrecognized value) refuses it with `auth.ErrRegistrationDisabled` before any lookup or write. Login and admin-created accounts are not affected. Readable before sign-in as `authSettings.allowRegistration` (`AUTH_ENABLED && AUTH_ALLOW_REGISTRATION`, set in `getAuthSettings`) |
| `DEFAULT_ADMIN_EMAIL` | `admin@lacylights.local` | Default admin email (used when auth first enabled) |
| `DEFAULT_ADMIN_PASSWORD` | (required when AUTH_ENABLED) | Default admin password |
| `JWT_SECRET` | (auto-generated) | Secret key for signing JWTs |
| `JWT_ACCESS_TTL` | `15m` | Access token lifetime |
| `JWT_REFRESH_TTL` | `168h` | Refresh token lifetime (7 days) |
| `PASSWORD_MIN_LENGTH` | `8` | Minimum password length |
| `DEVICE_AUTH_ENABLED` | `true` | Enable device-based authentication |
| `EXPORT_MAX_ROWS` | unset (unlimited) | Opt-in cap on rows in one data export (`Service.MaxRows`) |
| `EXPORT_MAX_CELLS` | unset (unlimited) | Opt-in cap on `LOOK_DETAILS` grid cells (`Service.MaxCells`) |
| `EXPORT_MAX_BYTES` | unset (unlimited) | Opt-in cap on encoded size of data exports and project JSON/Eos exports |
| `EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS` | unset (built-in 2) | Concurrent project (JSON/Eos) export bound |

### Database Environments

The database filename defaults based on the `ENV` environment variable. This allows different database files for different purposes, keeping production, development, and test data separate:

| ENV Value | Default Database | Purpose |
|-----------|-----------------|---------|
| `development` | `dev.db` | Local development (default) |
| `production` | `lacylights.db` | Production data |
| `integration` | `integration.db` | Integration tests (can be auto-cleaned) |
| `e2e` | `e2e.db` | End-to-end tests (can be auto-cleaned) |
| `test` | `dev.db` | Unit tests (typically use in-memory override) |

You can always override the default by setting `DATABASE_URL` explicitly:
```bash
# Run with integration database
ENV=integration ./lacylights-go

# Run with explicit database path (overrides ENV-based default)
DATABASE_URL=file:./custom.db ./lacylights-go
```

### Services and Ports

| Service | Port | Protocol |
|---------|------|----------|
| GraphQL API | 4000 (configurable via `PORT` env var) | HTTP |
| WebSocket | 4000 | WS |
| Art-Net | 6454 | UDP |

## Related Repositories

| Repository | Relationship |
|------------|--------------|
| [lacylights-fe](https://github.com/bbernstein/lacylights-fe) | Frontend consumes this GraphQL API |
| [lacylights-mcp](https://github.com/bbernstein/lacylights-mcp) | MCP server calls this API for AI features |
| [lacylights-test](https://github.com/bbernstein/lacylights-test) | Integration tests validate API contracts |
| [lacylights-terraform](https://github.com/bbernstein/lacylights-terraform) | Distribution infrastructure - releases uploaded here |
| [lacylights-rpi](https://github.com/bbernstein/lacylights-rpi) | Production platform - hosts this backend on Raspberry Pi |
| [lacylights-mac](https://github.com/bbernstein/lacylights-mac) | Production platform - hosts this backend on macOS |

## Important Notes

- Always run `make lint` before committing
- All changes go through PR, never commit directly to main
- GraphQL schema changes require `make generate`
- Art-Net tests require UDP port 6454 (may conflict in some environments)
- The GraphQL schema is the contract - changes affect all consumers

## Project Documentation

Key planning documents in the parent directory (e.g., `../RASPBERRY_PI_PRODUCT_PLAN.md`):
- **LACYLIGHTS_GO_REWRITE_PLAN.md** - Go backend rewrite and architecture plan
- **RASPBERRY_PI_PRODUCT_PLAN.md** - Hardware product architecture
- **GO_DISTRIBUTION_PLAN.md** - Binary distribution and releases
- **CONTRACT_TESTING_PLAN.md** - API contract testing strategy
