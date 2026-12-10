package secrets

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amp-labs/amp-common/logger"
)

// Snapshot is one version of the values a Source delivered, as applied. It never changes once applied, so values
// read from one Snapshot always belong together.
type Snapshot struct {
	version   string
	values    map[string]string
	appliedAt time.Time
}

// Version is the Source's name for this version, such as a Kubernetes resourceVersion.
func (s *Snapshot) Version() string {
	return s.version
}

// AppliedAt is when this process applied the version.
func (s *Snapshot) AppliedAt() time.Time {
	return s.appliedAt
}

// Lookup returns the value of key in this version, and whether it has one.
func (s *Snapshot) Lookup(key string) (string, bool) {
	if s == nil {
		return "", false
	}

	v, ok := s.values[key]

	return v, ok
}

// Store holds the newest Snapshot a Source applied and the credentials code follows. Reads (Secret.Value, Current)
// never lock. Its methods are safe for concurrent use.
type Store struct {
	current atomic.Pointer[Snapshot]

	// metrics says whether this store reports to the default Prometheus registry. Only the Default store does.
	metrics bool
	now     func() time.Time

	mu       sync.Mutex
	source   string
	followed map[string]*followed
	err      string
	errAt    time.Time
}

// followed is what the store knows about one key that code follows.
type followed struct {
	// initial is the value the first Follow of the key was given: the value in use until a Source has the key.
	initial string
	// changedAt is when the value in use last changed; zero while it is still initial.
	changedAt time.Time

	// exported and exportedFingerprint say which followedInfo series the Default store reports for the key.
	exported            bool
	exportedFingerprint string
}

var defaultStore = newStore(true) //nolint:gochecknoglobals

// NewStore returns an empty Store. Most code uses Default; a separate Store is for tests.
func NewStore() *Store {
	return newStore(false)
}

func newStore(metrics bool) *Store {
	return &Store{
		metrics:  metrics,
		now:      time.Now,
		followed: map[string]*followed{},
	}
}

// Default returns the process's Store: the one Follow, Handler and a service's startup use.
func Default() *Store {
	return defaultStore
}

// Current returns the newest applied Snapshot, or nil when no Source has applied one.
func (s *Store) Current() *Snapshot {
	return s.current.Load()
}

// Watch runs src until ctx is done or src stops, applying each version it delivers. It returns src's error.
func (s *Store) Watch(ctx context.Context, src Source) error {
	s.mu.Lock()
	s.source = src.Name()
	s.mu.Unlock()

	return src.Run(ctx, s)
}

// Apply installs a new version: values holds every key the Source has, not just the ones that changed. A key that
// was in the previous version but is missing or empty in values keeps its previous value. Applying the version
// already in place changes nothing.
func (s *Store) Apply(ctx context.Context, version string, values map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	prev := s.current.Load()
	next := make(map[string]string, len(values))

	for key, value := range values {
		if value != "" {
			next[key] = value
		}
	}

	var kept []string

	if prev != nil {
		for key, value := range prev.values {
			if _, ok := next[key]; !ok {
				next[key] = value

				kept = append(kept, key)
			}
		}
	}

	if prev != nil && prev.version == version && maps.Equal(prev.values, next) {
		s.err, s.errAt = "", time.Time{}

		return
	}

	now := s.now()
	snap := &Snapshot{version: version, values: next, appliedAt: now}

	var changed []string

	for key, f := range s.followed {
		before := f.initial
		if v, ok := prev.Lookup(key); ok {
			before = v
		}

		after := f.initial
		if v, ok := next[key]; ok {
			after = v
		}

		if before != after {
			f.changedAt = now

			changed = append(changed, key)
		}
	}

	s.current.Store(snap)
	s.err, s.errAt = "", time.Time{}

	slices.Sort(changed)
	slices.Sort(kept)

	log := logger.Get(ctx)

	log.Info("secrets: applied a new version", "source", s.source, "version", version,
		"keys", len(next), "followed_changed", changed)

	if len(kept) > 0 {
		log.Warn("secrets: these keys are gone or empty in the new version; this process keeps their last values "+
			"until it restarts", "source", s.source, "version", version, "keys", kept)
	}

	if s.metrics {
		recordApplied(now, len(changed))
		s.recordFollowedLocked()
	}
}

// Failed records that the Source could not deliver a version: the values in place stay. Status shows err until the
// next Apply. err must not hold a credential.
func (s *Store) Failed(ctx context.Context, err error) {
	if err == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	text := err.Error()
	if text != s.err {
		logger.Get(ctx).Warn("secrets: the source failed; credentials keep their current values",
			"source", s.source, "error", text)
	}

	s.err, s.errAt = text, s.now()

	if s.metrics {
		recordFailure()
	}
}

// Follow returns key's Secret. initial is its value until a Source has the key, normally the value read from the
// environment at startup. Follow is cheap but takes a lock: call it once, where the client that uses the credential
// is built, and keep the Secret.
func (s *Store) Follow(key, initial string) *Secret {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.followed[key]; !ok {
		s.followed[key] = &followed{initial: initial}

		if s.metrics {
			s.recordFollowedLocked()
		}
	}

	return &Secret{key: key, initial: initial, store: s}
}

// Follow returns key's Secret in the Default store. See Store.Follow.
func Follow(key, initial string) *Secret {
	return defaultStore.Follow(key, initial)
}

// valueLocked is the value in use for a followed key, and whether it came from the Source. s.mu must be held.
func (s *Store) valueLocked(key string, f *followed) (string, bool) {
	if v, ok := s.current.Load().Lookup(key); ok {
		return v, true
	}

	return f.initial, false
}
