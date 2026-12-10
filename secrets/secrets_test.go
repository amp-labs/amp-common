package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amp-labs/amp-common/future"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errForbidden   = errors.New(`secrets "env-secrets" is forbidden`)
	errWatchClosed = errors.New("watch closed")
)

func TestFollowKeepsInitialUntilSourceHasKey(t *testing.T) {
	t.Parallel()

	store := NewStore()
	token := store.Follow("TOKEN", "from-env")

	assert.Equal(t, "from-env", token.Value())
	assert.Nil(t, token.Current())

	store.Apply(t.Context(), "1", map[string]string{"OTHER": "x"})
	assert.Equal(t, "from-env", token.Value(), "a version without the key leaves the startup value")

	store.Apply(t.Context(), "2", map[string]string{"OTHER": "x", "TOKEN": "rotated"})
	assert.Equal(t, "rotated", token.Value())
	assert.Equal(t, "2", token.Current().Version())
}

func TestRemovedOrEmptyKeyKeepsLastValue(t *testing.T) {
	t.Parallel()

	store := NewStore()
	token := store.Follow("TOKEN", "from-env")

	store.Apply(t.Context(), "1", map[string]string{"TOKEN": "v1"})
	store.Apply(t.Context(), "2", map[string]string{})
	assert.Equal(t, "v1", token.Value(), "a key that disappears keeps its last value")

	store.Apply(t.Context(), "3", map[string]string{"TOKEN": ""})
	assert.Equal(t, "v1", token.Value(), "an emptied key keeps its last value")

	store.Apply(t.Context(), "4", map[string]string{"TOKEN": "v4"})
	assert.Equal(t, "v4", token.Value())
}

func TestSameVersionChangesNothing(t *testing.T) {
	t.Parallel()

	store := NewStore()
	clock := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }

	store.Follow("TOKEN", "from-env")
	store.Apply(t.Context(), "1", map[string]string{"TOKEN": "v1"})

	first := store.Current()

	clock = clock.Add(time.Minute)

	store.Apply(t.Context(), "1", map[string]string{"TOKEN": "v1"})

	assert.Same(t, first, store.Current(), "re-delivering the same version (a re-list) keeps the snapshot")
	assert.Equal(t, first.AppliedAt(), store.Status().Followed[0].ChangedAt)
}

func TestNewVersionWithSameValuesKeepsChangedAt(t *testing.T) {
	t.Parallel()

	store := NewStore()
	clock := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }

	store.Follow("TOKEN", "from-env")
	store.Apply(t.Context(), "1", map[string]string{"TOKEN": "v1"})

	changed := store.Status().Followed[0].ChangedAt

	clock = clock.Add(time.Minute)

	store.Apply(t.Context(), "2", map[string]string{"TOKEN": "v1", "UNRELATED": "y"})

	st := store.Status()
	assert.Equal(t, "2", st.Version, "a new version is recorded, so a tool sees the pod caught up")
	assert.Equal(t, changed, st.Followed[0].ChangedAt, "the followed value did not change")
}

func TestValueInReadsOneSnapshot(t *testing.T) {
	t.Parallel()

	store := NewStore()
	user := store.Follow("DB_USER", "user-a")
	password := store.Follow("DB_PASSWORD", "password-a")

	snap := password.Current()
	assert.Equal(t, "user-a", user.ValueIn(snap))
	assert.Equal(t, "password-a", password.ValueIn(snap))

	store.Apply(t.Context(), "1", map[string]string{"DB_USER": "user-b", "DB_PASSWORD": "password-b"})

	assert.Equal(t, "user-a", user.ValueIn(snap), "an old snapshot keeps its values")

	snap = password.Current()
	assert.Equal(t, "user-b", user.ValueIn(snap))
	assert.Equal(t, "password-b", password.ValueIn(snap))
}

func TestFixed(t *testing.T) {
	t.Parallel()

	key := Fixed("static")
	assert.Equal(t, "static", key.Value())
	assert.Empty(t, key.Key())
	assert.Nil(t, key.Current())
}

func TestNilSecretReadsEmpty(t *testing.T) {
	t.Parallel()

	var missing *Secret

	assert.Empty(t, missing.Value())
	assert.Empty(t, missing.Key())
	assert.Empty(t, missing.ValueIn(nil))
	assert.Nil(t, missing.Current())
}

func TestFollowTwiceKeepsFirstInitialForStatus(t *testing.T) {
	t.Parallel()

	store := NewStore()
	first := store.Follow("TOKEN", "a")
	second := store.Follow("TOKEN", "b")

	assert.Equal(t, "a", first.Value())
	assert.Equal(t, "b", second.Value(), "each Secret keeps the value it was given until the source has the key")

	st := store.Status()
	require.Len(t, st.Followed, 1)
	assert.Equal(t, Fingerprint("TOKEN", "a"), st.Followed[0].Fingerprint)

	store.Apply(t.Context(), "1", map[string]string{"TOKEN": "c"})
	assert.Equal(t, "c", first.Value())
	assert.Equal(t, "c", second.Value())
}

func TestStatus(t *testing.T) {
	t.Parallel()

	store := NewStore()
	clock := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return clock }

	store.Follow("B_TOKEN", "b-env")
	store.Follow("A_TOKEN", "a-env")

	status := store.Status()
	assert.False(t, status.Loaded)
	assert.Empty(t, status.Version)
	require.Len(t, status.Followed, 2)
	assert.Equal(t, "A_TOKEN", status.Followed[0].Name, "sorted by name")
	assert.False(t, status.Followed[0].FromSource)
	assert.True(t, status.Followed[0].ChangedAt.IsZero())

	store.Failed(t.Context(), errForbidden)

	status = store.Status()
	assert.Contains(t, status.Error, "forbidden")
	assert.Equal(t, clock, status.ErrorAt)

	clock = clock.Add(time.Second)

	store.Apply(t.Context(), "42", map[string]string{"A_TOKEN": "a-rotated", "B_TOKEN": "b-env"})

	status = store.Status()
	assert.True(t, status.Loaded)
	assert.Equal(t, "42", status.Version)
	assert.Equal(t, clock, status.LoadedAt)
	assert.Empty(t, status.Error, "an applied version clears the error")

	assert.Equal(t, Fingerprint("A_TOKEN", "a-rotated"), status.Followed[0].Fingerprint)
	assert.True(t, status.Followed[0].FromSource)
	assert.Equal(t, clock, status.Followed[0].ChangedAt)

	assert.Equal(t, Fingerprint("B_TOKEN", "b-env"), status.Followed[1].Fingerprint)
	assert.True(t, status.Followed[1].FromSource)
	assert.True(t, status.Followed[1].ChangedAt.IsZero(), "same value as at startup")
}

func TestHandlerServesStatusWithoutValues(t *testing.T) {
	t.Parallel()

	store := NewStore()
	store.Follow("TOKEN", "the-startup-token")
	store.Apply(t.Context(), "7", map[string]string{"TOKEN": "the-rotated-token", "UNFOLLOWED": "other-value"})

	rec := httptest.NewRecorder()
	store.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/secrets", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	body := rec.Body.String()
	for _, value := range []string{"the-startup-token", "the-rotated-token", "other-value", "UNFOLLOWED"} {
		assert.NotContains(t, body, value)
	}

	var st Status
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	assert.Equal(t, "7", st.Version)
	require.Len(t, st.Followed, 1)
	assert.Equal(t, Fingerprint("TOKEN", "the-rotated-token"), st.Followed[0].Fingerprint)

	rec = httptest.NewRecorder()
	store.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/debug/secrets", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestFingerprint(t *testing.T) {
	t.Parallel()

	assert.Empty(t, Fingerprint("TOKEN", ""))
	assert.Len(t, Fingerprint("TOKEN", "x"), 2*fingerprintBytes)
	assert.Equal(t, "aefcc7f455ec", Fingerprint("TOKEN", "x"), "a tool computes the same digest: it must never change")
	assert.NotEqual(t, Fingerprint("TOKEN", "x"), Fingerprint("TOKEN", "y"))
	assert.NotEqual(t, Fingerprint("TOKEN", "x"), Fingerprint("OTHER", "x"), "the name is part of the digest")
	assert.NotEqual(t, Fingerprint("A", "BC"), Fingerprint("AB", "C"), "name and value are separated")
}

// fakeSource delivers the versions sent on its channel.
type fakeSource struct {
	versions chan map[string]string
	failures chan error
}

func (f *fakeSource) Name() string { return "fake" }

func (f *fakeSource) Run(ctx context.Context, updates Updates) error {
	n := 0

	for {
		select {
		case <-ctx.Done():
			return nil
		case values := <-f.versions:
			n++
			updates.Apply(ctx, strconv.Itoa(n), values)
		case err := <-f.failures:
			updates.Failed(ctx, err)
		}
	}
}

func TestWatch(t *testing.T) {
	t.Parallel()

	store := NewStore()
	token := store.Follow("TOKEN", "from-env")
	src := &fakeSource{versions: make(chan map[string]string), failures: make(chan error)}

	ctx, cancel := context.WithCancel(t.Context())
	watching := future.GoContext(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, store.Watch(ctx, src)
	})

	src.versions <- map[string]string{"TOKEN": "v1"}

	src.failures <- errWatchClosed

	require.Eventually(t, func() bool { return store.Status().Error == "watch closed" }, time.Second, time.Millisecond)
	assert.Equal(t, "v1", token.Value(), "a failure keeps the values")
	assert.Equal(t, "fake", store.Status().Source)

	cancel()

	_, err := watching.Await()
	require.NoError(t, err)
}

// TestReadersNeverMixVersions applies versions while readers read a user and password pair from one snapshot: every
// pair must come from one version.
func TestReadersNeverMixVersions(t *testing.T) {
	t.Parallel()

	store := NewStore()
	user := store.Follow("DB_USER", "user-0")
	password := store.Follow("DB_PASSWORD", "password-0")

	var (
		stop   atomic.Bool
		mixed  atomic.Int64
		checks atomic.Int64
	)

	const readerCount = 8

	readers := make([]*future.Future[struct{}], 0, readerCount)

	for range readerCount {
		readers = append(readers, future.Go(func() (struct{}, error) {
			for !stop.Load() {
				snap := password.Current()
				u, p := user.ValueIn(snap), password.ValueIn(snap)

				if strings.TrimPrefix(u, "user-") != strings.TrimPrefix(p, "password-") {
					mixed.Add(1)
				}

				checks.Add(1)
			}

			return struct{}{}, nil
		}))
	}

	for i := 1; i <= 2000; i++ {
		n := strconv.Itoa(i)
		store.Apply(t.Context(), n, map[string]string{"DB_USER": "user-" + n, "DB_PASSWORD": "password-" + n})
	}

	stop.Store(true)

	for _, reader := range readers {
		_, err := reader.Await()
		require.NoError(t, err)
	}

	assert.Zero(t, mixed.Load())
	assert.Positive(t, checks.Load())
	assert.Equal(t, "user-2000", user.Value())
}
