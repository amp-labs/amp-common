# Package: envutil

Type-safe environment variable parsing with fluent API and extensive built-in type support.

## Usage

```go
// Basic usage with defaults
port := envutil.Int(ctx, "PORT", envutil.Default(8080)).Value()

// Chain transformations
port := envutil.String(ctx, "PORT",
    envutil.Transform(xform.Int64),
    envutil.Transform(xform.Positive[int64]),
).Value()

// Custom types
url := envutil.URL(ctx, "API_URL", envutil.Required()).Value()
dur := envutil.Duration(ctx, "TIMEOUT").ValueOrElse(30*time.Second)

// Context overrides (for testing)
ctx = envutil.WithEnvOverride(ctx, "PORT", "9000")
```

## Declaring a variable

```go
// Declare once, at package level, beside the name. It returns the name, so reads stay as they were.
var ClerkSecretKey = envutil.Declare("CLERK_SECRET_KEY", envutil.Sensitive(),
    envutil.Description("Clerk's backend API key, for reading users and organizations."))

key, err := envutil.String(ctx, ClerkSecretKey).Value()

// A name kept as a constant: declare it beside the constant.
var _ = envutil.Declare(clerkSecretKey, envutil.Sensitive())
```

- Options: `Sensitive`, `Description`, `Example`, `Unit`, `Owner`, `Deprecated`. Declaring a name twice merges them;
  `Sensitive` from either wins.
- `Sensitive` keeps the value out of recorded reads, observer events, `Value()`'s error (`errors.Is` still finds the
  parse error), `ValueOrElse`'s warning and a Reader's `String`.
- `Handler()` serves `Statuses()` as JSON (mount it at `/debug/env` on a debug port): every declared variable and every
  name the process read, each with whether it is set. Names and true/false only, never a value.
- Admin's environment variable catalog reads `Declare` calls from the source without running anything, as it reads
  feature flags' `Define` calls.

## Common Patterns

- Fluent API: `Reader[T]` with options (Default, Required, Validate, Transform)
- Built-in types: String, Int, Bool, Duration, URL, UUID, FilePath, DirPath, HostAndPort
- `ValueOrElse()` - Return value or fallback
- Context overrides for testing/multi-tenancy
- Recording/observation for debugging

## Gotchas

- Options applied in order (Default before Required, etc.)
- Context overrides take precedence over OS environment
- Recording/observers available for auditing env var reads
- A declaration inside a helper runs on every read (a lock and `runtime.Caller`); declare at package level

## Related

- `xform` - Transformers for validation
- `envtypes` - Types like HostPort, Path
