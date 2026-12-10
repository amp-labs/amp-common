package secrets

// Secret is one credential that code follows: Value returns the newest value a Source applied, or the value given
// to Follow until there is one. A Secret is safe for concurrent use and cheap to read; keep it and call Value at each
// use instead of copying the value into a client once. A nil *Secret reads as empty, as an unset string field would.
type Secret struct {
	key     string
	initial string
	// store is nil for a Fixed secret.
	store *Store
}

// Fixed returns a Secret whose value never changes and that no Store follows, for tests and for code that builds a
// client from a value that is not rotated.
func Fixed(value string) *Secret {
	return &Secret{initial: value}
}

// Key is the name the Secret follows, empty for a Fixed secret.
func (s *Secret) Key() string {
	if s == nil {
		return ""
	}

	return s.key
}

// Value returns the value to use now.
func (s *Secret) Value() string {
	if s == nil {
		return ""
	}

	if s.store == nil {
		return s.initial
	}

	return s.ValueIn(s.store.Current())
}

// ValueIn returns the value in snap, or the value given to Follow when snap is nil or lacks the key. Read every
// value that must match another from the same Snapshot (Current), so a reader never pairs a new user with an old
// password:
//
//	snap := password.Current()
//	user, pass := user.ValueIn(snap), password.ValueIn(snap)
func (s *Secret) ValueIn(snap *Snapshot) string {
	if s == nil {
		return ""
	}

	if v, ok := snap.Lookup(s.key); ok {
		return v
	}

	return s.initial
}

// Current returns the newest Snapshot of the Store this Secret is followed in, or nil when there is none (always nil
// for a Fixed secret).
func (s *Secret) Current() *Snapshot {
	if s == nil || s.store == nil {
		return nil
	}

	return s.store.Current()
}
