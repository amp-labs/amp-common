package secrets

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Status says what a process's credentials are and where they come from, without a single value: Handler serves it
// so a tool that rotates a credential can see the new value reach every pod.
type Status struct {
	// Source is what the Store watches, empty when nothing is (credentials keep their startup values).
	Source string `json:"source,omitempty"`
	// Loaded says whether the Source has applied a version.
	Loaded bool `json:"loaded"`
	// Version is the applied version, such as the Kubernetes Secret's resourceVersion. A process is up to date when
	// it equals the Source's newest version.
	Version string `json:"version,omitempty"`
	// LoadedAt is when Version was applied.
	LoadedAt time.Time `json:"loadedAt,omitzero"`
	// Error is the Source's newest failure since the last applied version; the values in place stay.
	Error string `json:"error,omitempty"`
	// ErrorAt is when Error happened.
	ErrorAt time.Time `json:"errorAt,omitzero"`
	// Followed is every credential the process follows, by name. A credential the process reads but does not follow
	// (see the process's environment variables) takes a restart to change.
	Followed []FollowedStatus `json:"followed"`
}

// FollowedStatus is one followed credential.
type FollowedStatus struct {
	// Name is the credential's name, as in the environment.
	Name string `json:"name"`
	// Fingerprint identifies the value in use (Fingerprint), empty when the value is empty.
	Fingerprint string `json:"fingerprint,omitempty"`
	// FromSource is true when the value came from the Source, false when it is still the value read at startup.
	FromSource bool `json:"fromSource"`
	// ChangedAt is when the value in use last changed, zero when it never has.
	ChangedAt time.Time `json:"changedAt,omitzero"`
}

// Status returns the store's Status.
func (s *Store) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()

	status := Status{
		Source:   s.source,
		Error:    s.err,
		ErrorAt:  s.errAt,
		Followed: make([]FollowedStatus, 0, len(s.followed)),
	}

	if snap := s.current.Load(); snap != nil {
		status.Loaded = true
		status.Version = snap.version
		status.LoadedAt = snap.appliedAt
	}

	for key, f := range s.followed {
		value, fromSource := s.valueLocked(key, f)

		status.Followed = append(status.Followed, FollowedStatus{
			Name:        key,
			Fingerprint: Fingerprint(key, value),
			FromSource:  fromSource,
			ChangedAt:   f.changedAt,
		})
	}

	slices.SortFunc(status.Followed, func(a, b FollowedStatus) int {
		return strings.Compare(a.Name, b.Name)
	})

	return status
}

// Handler serves the Default store's Status as JSON. It only reads: anything but GET or HEAD is refused.
func Handler() http.Handler {
	return defaultStore.Handler()
}

// Handler serves the store's Status as JSON. It only reads: anything but GET or HEAD is refused.
func (s *Store) Handler() http.Handler {
	return http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			resp.Header().Set("Allow", "GET, HEAD")
			http.Error(resp, "method not allowed", http.StatusMethodNotAllowed)

			return
		}

		body, err := json.Marshal(s.Status())
		if err != nil {
			http.Error(resp, "cannot encode the status", http.StatusInternalServerError)

			return
		}

		resp.Header().Set("Content-Type", "application/json")
		resp.Header().Set("Cache-Control", "no-store")

		if req.Method == http.MethodGet {
			_, _ = resp.Write(body)
		}
	})
}
