# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Overview

`amp-common` is a Go library repository containing shared utilities and packages used across Ampersand projects. This is not a standalone application but a collection of reusable Go packages.

## Commands

### Testing

```bash
make test       # Run all tests
make race       # Run tests with race detection
go test -v ./...  # Run tests with verbose output
```

### Linting and Formatting

```bash
make fix               # Run all formatters and linters with auto-fix
make fix/sort          # Same as fix but with sorted output
make lint              # Run linters without auto-fix
make format            # Alias for 'make fix'
make fix-markdown      # Fix markdown files
```

The linting stack includes:

- `wsl` - Whitespace linter (allows cuddle declarations)
- `gci` - Go import formatter
- `golangci-lint` - Comprehensive Go linter (configured via `.golangci.yml`)

### Running a Single Test

```bash
go test -v -run TestName ./package-name
```

## Architecture

### Core Packages

**`actor`** - Actor model implementation with message passing

- Provides generic `Actor[Request, Response]` with concurrent message processing
- Actors have mailboxes (channels) and process messages sequentially
- Includes Prometheus metrics for monitoring actor performance
- `Ref` type provides methods: `Send`, `SendCtx`, `Request`, `RequestCtx`, `Publish`, `PublishCtx`
- Actors can panic-recover gracefully and notify callers of failures

**`pool`** - Generic object pooling with lifecycle management

- Thread-safe pool for any `io.Closer` objects
- Dynamic growth, configurable idle cleanup
- Includes Prometheus metrics for pool monitoring
- Uses channels and semaphores for concurrency control

**`simultaneously`** - Parallel execution utility

- `Do(maxConcurrent int, ...func(context.Context) error)` - Run functions in parallel
- Returns first error encountered, cancels remaining on error
- Automatic panic recovery with stack traces
- Semaphore-based concurrency limiting
- Prometheus metrics (active executions, execution count by outcome, time
  spent) labeled per executor via `NewDefaultExecutor(n, WithName("x"))`

**`diskmap`** - Disk-backed `map[string][]byte` for data that outgrows memory

- `Open(dir, opts...)`, then `Get`/`AppendValue`/`Add`/`Remove`/`Contains`/`Range`/`Sync`; `Close` takes a final checkpoint
- Append-only segment files plus a sharded on-disk extendible hash index behind fixed-size page caches
- `WithMemoryLimit` caps memory (default 64 MiB); `WithValueCache` carves out a hot-value cache
- File I/O happens outside locks; background goroutines flush writes, write back index pages and compact
- Crash-safe by default (writes reach the OS before returning); `Sync()` / `WithSyncWrites()` for power-loss durability
- Recovery replays the log after the last copy-on-write index checkpoint, so reopening after a crash is fast at any size

**`envutil`** - Type-safe environment variable parsing

- Fluent API with `Reader[T]` type for chaining operations
- Built-in support for: strings, ints, bools, durations, URLs, UUIDs, file paths, etc.
- Options pattern: `Default()`, `Required()`, `Validate()`, etc.
- Example: `envutil.Int("PORT", envutil.Default(8080)).Value()`

**`secrets`** - Credentials that can be rotated without a restart

- A `Source` delivers each new version to a `Store`; code calls `Follow(name, startupValue)` once and
  `Secret.Value()` at each use (~5 ns, lock-free)
- `ValueIn(snapshot)` reads values that must match (a user and its password) from one version
- `Handler()` serves `Status` (version applied, fingerprints of followed values, never a value)

**`startup`** - Application initialization and environment configuration

- Load environment variables from files specified in ENV_FILE
- Semicolon-separated file paths support (e.g., `/path/to/.env;/path/to/.env.local`)
- Configurable override behavior for existing environment variables
- Functions: `ConfigureEnvironment()`, `ConfigureEnvironmentFromFiles()`, `WithAllowOverride()`

**`feature`** - Feature flags with runtime rollouts and percentage targeting

- Define flags in code with `feature.Define(name, feature.Off())` and check
  them with `flag.Enabled(ctx)`
- `Rollout` is pure data, evaluated as `Denied` > `Allowed` > `Percentages`
  (OR) > `Default`; JSON-serializable
- Percentages bucket by xxh3 of flag name + salt + dimension + value:
  deterministic, monotonic, independent per flag
- Built-in dimensions: `Host` (hostname), `Stage`, `Region`; programs declare
  their own as `feature.Dimension` constants
- The subject travels in the context via `WithAttribute`/`WithSubject`;
  `SetGlobalAttribute` sets process-wide values
- Runtime changes: `flag.Set`, `FileSource` (polled JSON), `EnvSource`
  (`FEATURE_<NAME>=on|off|25% user`), `Multi`, HTTP `Handler`
- Prometheus metrics for evaluations, changes, and undefined lookups

**`telemetry`** - OpenTelemetry tracing integration

- `Initialize(ctx, config)` - Set up OTLP tracing
- `LoadConfigFromEnv()` - Load config from environment variables
- Auto-detects Kubernetes environments and uses cluster-local collector
- Environment variables: `OTEL_ENABLED`, `OTEL_SERVICE_NAME`, `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`
- `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is used verbatim and must include the signal path (e.g. `http://collector:4318/v1/traces`)

**`logger`** - Structured logging utilities

- Built on Go's `slog` package
- Integrates with OpenTelemetry context
- Optional OpenTelemetry integration via `go.opentelemetry.io/contrib/bridges/otelslog`
  - Enable with `Options{EnableOtel: true}` when configuring logging
  - When enabled, logs are sent to both console and OpenTelemetry
  - Disabled by default (opt-in feature)
  - Allows logs to be correlated with traces and exported via OTLP
  - Runtime suppression: Use `WithSuppressOtel(ctx, true)` to selectively suppress OTel logging while keeping console output
    - Useful for high-frequency operations or non-sampled contexts
    - If no suppression flag is present and OTel is configured, OTel logging runs by default
- Source code location tracking via `AddSource` option
  - Enable with `Options{AddSource: true}` or environment variable `LOG_ADD_SOURCE=true`
  - When enabled, logs include file name and line number where the log was generated
  - Applied to both slog handlers (JSON/Text) and OpenTelemetry handler
  - Useful for debugging but adds overhead - typically disabled in production

**`cli`** - CLI utilities for terminal interaction

- Banner/divider generation with Unicode box drawing
- `BannerAutoWidth()`, `DividerAutoWidth()` - Auto-detect terminal size
- Prompt utilities for user input
- Set `AMP_NO_BANNER=true` to suppress banners

**`cmd`** - Command execution wrapper

- Fluent API for building `exec.Cmd` instances
- Methods: `SetDir()`, `SetStdin()`, `SetStdout()`, `SetStderr()`, `AppendEnv()`, etc.
- Returns exit code and error separately

### Utility Packages

- **`lazy`** - Lazy initialization with thread-safety
- **`try`** - Result type for error handling (`Try[T]` with `Value` and `Error`)
- **`should`** - Utilities for cleanup operations (e.g., `should.Close()`)
- **`shutdown`** - Graceful shutdown coordination
- **`bgworker`** - Background worker management
- **`utils`** - Misc utilities (channels, context, JSON, sleep, dedup)
- **`xform`** - Type transformations and conversions
- **`maps`** - Generic map utilities with red-black tree implementation
- **`set`** - Generic set implementation with red-black tree backing
- **`tuple`** - Generic tuple types
- **`compare`** - Comparison utilities
- **`sortable`** - Sortable interface with `LessThan` comparison for ordering
- **`collectable`** - Interface combining `Hashable` and `Comparable` for use in Map/Set data structures
- **`errors`** - Error utilities with collection support
- **`retry`** - Flexible retry mechanism with exponential backoff, jitter, and retry budgets
- **`ratelimit`** - Rate limiter contract that enforces no limit itself: `Limiter.Reserve` returns a `Reservation` (`OK`, `Delay`, `Done(Status, ...ThrottleParams)`); `LimiterBuilder`/`ReservationBuilder` assemble them from functions (an empty `LimiterBuilder` allows every call); `WithRateLimiter`/`GetRateLimiter`/`HasRateLimiter` carry a `Limiter` in a context
- **`validate`** - Validation interfaces (`HasValidate`, `HasValidateWithContext`) with panic recovery and Prometheus metrics
- **`assert`** - Assertion utilities for testing
- **`hashing`** - Hashing utilities
- **`sanitize`** - String sanitization
- **`jsonpath`** - JSONPath bracket notation utilities for field mapping (parsing, validation, nested path operations)
- **`script`** - Script execution utilities
- **`build`** - Build information utilities
- **`http/transport`** - HTTP transport configuration with DNS caching
- **`channels`** - Channel utilities (`CloseChannelIgnorePanic`)
- **`closer`** - Resource management utilities for `io.Closer` (`Closer` collector, `CloseOnce`, `HandlePanic`, `CustomCloser`)
- **`optional`** - Type-safe Optional/Maybe type (`Some[T]`, `None[T]`, `Map`, `FlatMap`)
- **`pointer`** - Pointer utilities (`To[T]`, `Value[T]`)
- **`stage`** - Environment detection (local, test, dev, staging, prod)
- **`region`** - Deployment region detection (us, eu) via the `REGION` env var
- **`using`** - Resource management pattern (try-with-resources/using statement)
- **`future`** - Future/Promise implementation for async programming (`Go`, `GoContext`, `Await`, `Map`, `Combine`)
- **`envtypes`** - Common environment variable types (HostPort, Path)
- **`contexts`** - Context utilities (`EnsureContext`, `IsContextAlive`, `WithValue[K,V]`, `GetValue[K,V]`)
- **`emoji`** - Emoji constants for terminal output and UI (Rocket, Fire, ThumbsUp, Warning, etc.)
- **`zero`** - Zero value utilities for generic types (`Value[T]()`, `IsZero[T](value)`)
- **`debug`** - Debugging utilities (for local development only, not for production use)
- **`bugreport`** - Standardized bug-report slog records (`Submit(ctx, Report{...})`) for a log-sink -> tracker pipeline

## Dependency Management

This repository is a Go module (`github.com/amp-labs/amp-common`). It uses Go 1.25.5.

### Private Dependencies

The codebase uses private GitHub repositories. When working with this code:

- Set `GOPRIVATE="github.com/amp-labs/*"`
- SSH authentication is required for private repos

### Updating Dependencies

When changes are pushed to `main`, Cloud Build automatically:

1. Creates a PR in the `server` repository to update `amp-common` dependency
2. Closes old auto-update PRs
3. Auto-merges the new PR

## Testing Philosophy

- Tests use `github.com/stretchr/testify` for assertions
- Package `debug` is for local debugging only and should not be imported in production code

## Linter Configuration

The `.golangci.yml` enables most linters but disables:

- `gochecknoinits` - Allows `init()` functions
- `exhaustruct` - Zero-valued fields are acceptable
- `testpackage` - Not doing black-box testing
- `wrapcheck` - Too noisy
- `funlen`, `cyclop`, `gocognit` - Function complexity checks disabled
- `gochecknoglobals` - Global variables allowed for legitimate use cases

Special rules:

- Variable naming accepts both "Id" and "ID" (via revive)
- Short variable names allowed within 15 lines (via varnamelen)

## Prometheus Metrics

Many packages expose Prometheus metrics:

- Actor: message counts, processing time, panics, queue depth
- Simultaneously: active executions, executions by outcome, execution time
- Pool: object counts, creation/close events, errors
- Metrics use subsystem labels for multi-tenancy
