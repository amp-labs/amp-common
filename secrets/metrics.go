package secrets

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// appliedTotal counts versions the Default store applied.
	appliedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "secrets_versions_applied_total",
		Help: "The total number of credential versions applied from the watched source",
	})

	// followedChangedTotal counts changes to the value of a followed credential (a rotation reaching the process).
	followedChangedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "secrets_followed_changes_total",
		Help: "The total number of times the value in use of a followed credential changed",
	})

	// sourceFailuresTotal counts the source's failures to deliver (Store.Failed).
	sourceFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "secrets_source_failures_total",
		Help: "The total number of times the watched source failed to deliver credentials",
	})

	// appliedTimestamp is when the version in place was applied.
	appliedTimestamp = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "secrets_version_applied_timestamp_seconds",
		Help: "When the credential version in place was applied, in seconds since the epoch",
	})

	// followedInfo is 1 for each followed credential and the fingerprint of the value in use, so a query sees a
	// rotation reach every pod without asking each one:
	//
	//	count by (fingerprint) (secrets_followed_info{name="SVIX_AUTH_TOKEN"})
	//
	// Labels:
	//   - name: the credential's name. Code follows a fixed set, so the label set is bounded.
	//   - fingerprint: Fingerprint of the value in use; it changes only when the credential is rotated.
	followedInfo = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "secrets_followed_info",
		Help: "1 for each followed credential, labeled with the fingerprint of the value in use",
	}, []string{"name", "fingerprint"})
)

func recordApplied(at time.Time, changed int) {
	appliedTotal.Inc()
	followedChangedTotal.Add(float64(changed))
	appliedTimestamp.Set(float64(at.UnixNano()) / float64(time.Second))
}

func recordFailure() {
	sourceFailuresTotal.Inc()
}

// recordFollowedLocked brings followedInfo up to date with the values in use. It sets a changed credential's new
// series before deleting its old one, so a scrape never misses a credential. s.mu must be held.
func (s *Store) recordFollowedLocked() {
	for key, f := range s.followed {
		value, _ := s.valueLocked(key, f)
		fingerprint := Fingerprint(key, value)

		if f.exported && f.exportedFingerprint == fingerprint {
			continue
		}

		followedInfo.WithLabelValues(key, fingerprint).Set(1)

		if f.exported {
			followedInfo.DeleteLabelValues(key, f.exportedFingerprint)
		}

		f.exported, f.exportedFingerprint = true, fingerprint
	}
}
