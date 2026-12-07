# LacyLights Go Server

A high-performance Go implementation of the LacyLights lighting control system backend. This server provides a GraphQL API for managing theatrical lighting fixtures, scenes, cue lists, and real-time DMX output via Art-Net.

## Features

- **GraphQL API**: Full-featured API for lighting control operations
- **Art-Net Support**: Real-time DMX output over UDP (Art-Net protocol)
- **SQLite Database**: Lightweight, embedded database using Prisma-style schema
- **Cross-Platform**: Builds for Linux (ARM/AMD64), macOS, and Windows
- **Raspberry Pi Ready**: Optimized for deployment on Raspberry Pi hardware

## Quick Start

### Prerequisites

- Go 1.26 or later
- Make (optional, for convenience commands)

### Build and Run

```bash
# Build the server
make build

# Run with default settings
./build/bin/server

# Run with custom settings
DATABASE_URL="file:./data.db" PORT=4000 ./build/bin/server
```

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `4000` | HTTP server port |
| `DATABASE_URL` | `file:./lacylights.db` | SQLite database path |
| `ARTNET_ENABLED` | `true` | Art-Net output on or off. `false` (or `0`) is a hard off: the server sends no Art-Net packets, ignores any broadcast address saved in Settings, and refuses to turn output on from the app. |
| `ARTNET_BROADCAST` | unset | Art-Net broadcast address at start-up. A broadcast address saved in Settings replaces it. Turning Art-Net off and back on in Settings keeps this address (or the one saved in Settings, if there is one). If neither is set, packets go only to this computer (localhost) until an address is saved. Turning Art-Net off and back on with neither set switches to `255.255.255.255`. |
| `AUTH_ALLOW_REGISTRATION` | `true` | When sign-in is on (`AUTH_ENABLED=true`), whether anyone can create their own account. `false` turns off self sign-up: the register mutation is refused and admins create accounts instead. Existing accounts still sign in as usual. Unset or empty means `true`. Values Go reads as true or false (`true`/`false`, `1`/`0`, `t`/`f`) are used as given; any other value (for example `yes`, `on`, or a typo) also turns it off, with a warning in the log. Clients can read the result before sign-in as `authSettings.allowRegistration`, which is `false` whenever sign-in is off. |
| `EXPORT_MAX_ROWS` | unset (unlimited) | Max data rows in one CSV/XLSX data export (a table, or a workbook's total) |
| `EXPORT_MAX_CELLS` | unset (unlimited) | Max cells in a dynamic-width `LOOK_DETAILS` grid |
| `EXPORT_MAX_BYTES` | unset (unlimited) | Max file size in bytes of any export (CSV/XLSX data exports and project JSON / Eos ASCII exports), measured before the base64 wrapping in the GraphQL response |
| `EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS` | unset (built-in `2`) | How many whole-project (JSON or Eos) exports may run at once |

#### Export limits (opt-in)

Export limits are **off by default**. LacyLights is mainly used in-house, where
large projects must always export quickly, so an unset, `0`, negative or
non-numeric `EXPORT_MAX_ROWS` / `EXPORT_MAX_CELLS` / `EXPORT_MAX_BYTES` value
means "no limit". `EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS` is a concurrency bound,
not a size limit, and is never unlimited: an unset, `0`, negative or non-numeric
value keeps its built-in default of `2`. A set but negative or non-numeric value
logs a warning at startup. Only set these for a restricted deployment such as a
public demo. Suggested demo values:

```bash
EXPORT_MAX_ROWS=100000        # 100k rows
EXPORT_MAX_CELLS=5000000      # 5M cells
EXPORT_MAX_BYTES=20971520     # 20 MiB file size; the base64 GraphQL response is ~1/3 larger
EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS=1
```

An export over a configured limit fails with a GraphQL error such as
`export is too large: LOOKS has about 150000 rows, over this server's export limit of 100000 rows`
or `export file is too large: project JSON export is 25000000 bytes, over this server's export limit of 20971520 bytes`.
`EXPORT_MAX_BYTES` takes a plain byte count (no `MB` suffix).

For whole-project JSON and Eos ASCII exports only `EXPORT_MAX_BYTES` applies
(`EXPORT_MAX_ROWS` and `EXPORT_MAX_CELLS` cover CSV/XLSX data exports), and it is
checked after the export is built: it limits what the server returns, not its
peak memory use. `EXPORT_MAX_CONCURRENT_PROJECT_EXPORTS` is what bounds the
memory those exports can use at once. The startup banner
prints the active limits (`Export caps: none (unlimited)` by default).

## Development

### Project Structure

```
lacylights-go/
├── cmd/server/          # Main application entry point
├── internal/
│   ├── config/          # Configuration management
│   ├── database/        # Database layer and migrations
│   ├── graph/           # GraphQL resolvers and schema
│   ├── models/          # Domain models
│   └── artnet/          # Art-Net protocol implementation
├── pkg/                 # Public packages
├── test/                # Integration tests
├── go.mod
├── go.sum
└── Makefile
```

### Common Commands

```bash
# Run tests
make test

# Run tests with coverage
make test-coverage

# Run linter
make lint

# Generate GraphQL code
make generate

# Build for all platforms
make build-all

# Clean build artifacts
make clean
```

### GraphQL Schema

The GraphQL API is defined in `internal/graph/schema.graphqls`. After modifying the schema, regenerate the resolver code:

```bash
make generate
```

## API Overview

### Queries

- `projects` - List all projects
- `project(id: ID!)` - Get a specific project
- `fixtureDefinitions` - List fixture definitions
- `systemInfo` - Get system status and configuration
- `dmxOutput(universe: Int!)` - Get current DMX channel values

### Mutations

- `createProject` / `updateProject` / `deleteProject` - Project management
- `createScene` / `updateScene` / `deleteScene` - Scene management
- `createCueList` / `addCueToCueList` - Cue list management
- `startCueList` / `nextCue` / `stopCueList` - Playback control
- `setChannelValue` - Direct DMX control
- `fadeToBlack` - Emergency blackout

### Subscriptions

- `dmxOutput` - Real-time DMX value updates
- `playbackStatus` - Cue list playback state changes

## Building for Raspberry Pi

```bash
# Build for Raspberry Pi (ARM64)
GOOS=linux GOARCH=arm64 go build -o lacylights-arm64 ./cmd/server

# Build for older Raspberry Pi (ARM32)
GOOS=linux GOARCH=arm GOARM=7 go build -o lacylights-arm ./cmd/server
```

## Testing

Run unit tests:
```bash
make test
```

Run with coverage report:
```bash
make test-coverage
open coverage.html
```

## Project Documentation

For comprehensive implementation plans and architecture decisions, see the parent directory documentation:

- [LACYLIGHTS_GO_REWRITE_PLAN.md](../LACYLIGHTS_GO_REWRITE_PLAN.md) - Complete Go rewrite implementation plan and architecture
- [RASPBERRY_PI_PRODUCT_PLAN.md](../RASPBERRY_PI_PRODUCT_PLAN.md) - Turnkey Raspberry Pi product architecture and deployment
- [GO_DISTRIBUTION_PLAN.md](../GO_DISTRIBUTION_PLAN.md) - Binary distribution and release workflow coordination
- [CONTRACT_TESTING_PLAN.md](../CONTRACT_TESTING_PLAN.md) - Contract test suite for API compatibility verification

## Related Repositories

- [lacylights-fe](https://github.com/bbernstein/lacylights-fe) - Next.js frontend
- [lacylights-mcp](https://github.com/bbernstein/lacylights-mcp) - MCP server for AI integration
- [lacylights-test](https://github.com/bbernstein/lacylights-test) - Contract test suite
- [lacylights-rpi](https://github.com/bbernstein/lacylights-rpi) - Raspberry Pi deployment

## License

MIT License - See [LICENSE](LICENSE) for details.
