package envutil

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Var is what the code says about one environment variable. It is declared once, next to the name, and read
// back two ways: at runtime from the registry (Declared, Handler), and without running anything by a scanner that
// reads the Declare call's arguments from the source, the way feature flags' Define calls are read.
type Var struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Example     string `json:"example,omitempty"`
	Unit        string `json:"unit,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Deprecated  string `json:"deprecated,omitempty"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Where       string `json:"where"` // file:line of the Declare call
}

// DeclareOption says one thing about a declared variable.
type DeclareOption func(*Var)

// Sensitive marks a variable whose value must never be shown: envutil leaves it out of recorded reads, observer
// events, errors and a Reader's String, and anything that lists variables shows only whether it is set.
func Sensitive() DeclareOption { return func(v *Var) { v.Sensitive = true } }

// Description is a sentence or two on what the variable changes, for people who set it.
func Description(text string) DeclareOption { return func(v *Var) { v.Description = text } }

// Example is a value that shows the expected shape ("30s", "https://api.example.com"). Never a real secret.
func Example(value string) DeclareOption { return func(v *Var) { v.Example = value } }

// Unit says what a number counts: "seconds", "bytes", "requests per second".
func Unit(unit string) DeclareOption { return func(v *Var) { v.Unit = unit } }

// Owner names the team that answers for the variable.
func Owner(team string) DeclareOption { return func(v *Var) { v.Owner = team } }

// Deprecated says the variable is on its way out, and what to use instead.
func Deprecated(why string) DeclareOption { return func(v *Var) { v.Deprecated = why } }

//nolint:gochecknoglobals
var (
	declMu   sync.RWMutex
	declared = map[string]Var{}
)

// Declare records what the code says about a variable and returns its name, so a declaration stands wherever the
// name did:
//
//	var ClerkSecretKey = envutil.Declare("CLERK_SECRET_KEY", envutil.Sensitive(),
//		envutil.Description("Clerk's backend API key, for user and organization lookups."))
//
//	key, err := envutil.String(ctx, ClerkSecretKey).Value()
//
// A name kept as a constant is declared beside it: var _ = envutil.Declare(ClerkSecretKey, envutil.Sensitive()).
// Declaring a name twice merges what both say; Sensitive from either one wins.
func Declare(name string, opts ...DeclareOption) string {
	decl := Var{Name: name}
	for _, opt := range opts {
		opt(&decl)
	}

	if _, file, line, ok := runtime.Caller(1); ok {
		decl.Where = fmt.Sprintf("%s:%d", file, line)
	}

	declMu.Lock()
	defer declMu.Unlock()

	if old, ok := declared[name]; ok {
		decl = merge(old, decl)
	}

	declared[name] = decl

	return name
}

// merge is what two declarations of one name say together: the newer one's fields, the older one's where the newer
// says nothing, Sensitive if either says it, and both places.
func merge(old, newer Var) Var {
	newer.Sensitive = newer.Sensitive || old.Sensitive

	for _, f := range []struct{ dst, src *string }{
		{&newer.Description, &old.Description}, {&newer.Example, &old.Example}, {&newer.Unit, &old.Unit},
		{&newer.Owner, &old.Owner}, {&newer.Deprecated, &old.Deprecated},
	} {
		if *f.dst == "" {
			*f.dst = *f.src
		}
	}

	if old.Where != "" && !strings.Contains(newer.Where, old.Where) {
		newer.Where = old.Where + ", " + newer.Where
	}

	return newer
}

// Declared lists every declared variable, by name.
func Declared() []Var {
	declMu.RLock()
	defer declMu.RUnlock()

	out := make([]Var, 0, len(declared))
	for _, v := range declared {
		out = append(out, v)
	}

	slices.SortFunc(out, func(a, b Var) int { return strings.Compare(a.Name, b.Name) })

	return out
}

// IsSensitive says whether a variable was declared Sensitive.
func IsSensitive(name string) bool {
	declMu.RLock()
	defer declMu.RUnlock()

	return declared[name].Sensitive
}

// redacted is what stands for a sensitive value wherever envutil would otherwise print it.
const redacted = "[redacted]"

// Status is one variable as a running process sees it: what the code says about it, whether it is set, and whether
// this process read it. Never its value.
type Status struct {
	Var

	Declared bool `json:"declared"`
	Set      bool `json:"set"`
	Read     bool `json:"read"`
}

// Statuses lists every declared variable and every variable this process has read, declared or not.
func Statuses() []Status {
	names := map[string]bool{}

	readKeys.Range(func(k, _ any) bool {
		names[k.(string)] = true //nolint:forcetypeassert

		return true
	})

	declMu.RLock()
	defer declMu.RUnlock()

	for k := range declared {
		names[k] = true
	}

	out := make([]Status, 0, len(names))
	for name := range names {
		v, isDeclared := declared[name]
		if !isDeclared {
			v = Var{Name: name}
		}

		_, set := os.LookupEnv(name)
		_, read := readKeys.Load(name)
		out = append(out, Status{Var: v, Declared: isDeclared, Set: set, Read: read})
	}

	slices.SortFunc(out, func(a, b Status) int { return strings.Compare(a.Name, b.Name) })

	return out
}

// readKeys is every name this process has read. Names only: it stays small and holds nothing secret.
var readKeys sync.Map //nolint:gochecknoglobals

// noteRead remembers that this process read a name; after the first read of a name it only loads.
func noteRead(key string) {
	if _, ok := readKeys.Load(key); !ok {
		readKeys.Store(key, true)
	}
}

// Handler serves Statuses as JSON, for a debug port beside feature.Handler's /debug/flags. It never serves a value.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(Statuses())
	})
}
