package secrets

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportedFingerprints returns the fingerprints followedInfo reports for name.
func exportedFingerprints(t *testing.T, name string) []string {
	t.Helper()

	metrics := make(chan prometheus.Metric, 64)
	followedInfo.Collect(metrics)
	close(metrics)

	var found []string

	for metric := range metrics {
		var out dto.Metric

		require.NoError(t, metric.Write(&out))

		labels := map[string]string{}
		for _, pair := range out.GetLabel() {
			labels[pair.GetName()] = pair.GetValue()
		}

		if labels["name"] == name {
			found = append(found, labels["fingerprint"])
		}
	}

	return found
}

func TestFollowedInfoMovesToTheNewFingerprint(t *testing.T) {
	t.Parallel()

	const name = "SECRETS_METRICS_TEST_TOKEN"

	forget := func() { followedInfo.DeletePartialMatch(prometheus.Labels{"name": name}) }
	forget()
	t.Cleanup(forget)

	store := newStore(true)
	store.Follow(name, "startup")

	assert.Equal(t, []string{Fingerprint(name, "startup")}, exportedFingerprints(t, name))

	store.Apply(t.Context(), "2", map[string]string{name: "rotated"})
	assert.Equal(t, []string{Fingerprint(name, "rotated")}, exportedFingerprints(t, name),
		"the old fingerprint's series is gone")

	store.Apply(t.Context(), "3", map[string]string{name: "rotated", "OTHER": "x"})
	assert.Equal(t, []string{Fingerprint(name, "rotated")}, exportedFingerprints(t, name))
}
