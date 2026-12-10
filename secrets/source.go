package secrets

import "context"

// Source delivers versions of a set of credentials to a Store (Store.Watch). The server's Source watches a
// Kubernetes Secret; others could read a mounted directory or a secret manager.
type Source interface {
	// Name says what the Source watches, for Status and logs, such as "kubernetes secret default/env-secrets".
	Name() string

	// Run delivers a version to updates.Apply whenever one appears, and reports failures to updates.Failed, until
	// ctx is done. It returns nil when ctx is done and an error only when it cannot go on.
	Run(ctx context.Context, updates Updates) error
}

// Updates is where a Source delivers. Store implements it.
type Updates interface {
	// Apply installs a version. values holds every key the Source has, not only the ones that changed.
	Apply(ctx context.Context, version string, values map[string]string)

	// Failed reports that the Source could not deliver; the values in place stay. err must not hold a credential.
	Failed(ctx context.Context, err error)
}

var _ Updates = (*Store)(nil)
