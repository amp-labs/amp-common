package secrets

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/amp-labs/amp-common/envutil"
	"github.com/amp-labs/amp-common/future"
	"github.com/amp-labs/amp-common/logger"
)

// The benchmarks below answer what following a credential costs the code that reads it on every request, compared
// with the ways code reads configuration today.
//
//	go test -run '^$' -bench . -benchmem ./secrets/

// sinkString keeps the compiler from dropping reads.
var sinkString string //nolint:gochecknoglobals

// benchStore is a Store holding a Secret-sized version: 64 keys, 16 of them followed.
func benchStore(b *testing.B) (*Store, *Secret) {
	b.Helper()

	store := NewStore()

	values := map[string]string{}
	for i := range 64 {
		values[fmt.Sprintf("KEY_%02d", i)] = fmt.Sprintf("value-%02d-%s", i, "0123456789abcdef0123456789abcdef")
	}

	var token *Secret

	for i := range 16 {
		s := store.Follow(fmt.Sprintf("KEY_%02d", i), "initial")
		if i == 7 {
			token = s
		}
	}

	store.Apply(quietContext(), "1", values)

	return store, token
}

// quietContext logs nothing, so a benchmark that applies versions measures the apply, not the log.
func quietContext() context.Context {
	return logger.WithMuted(context.Background(), true)
}

func BenchmarkValue(b *testing.B) {
	_, token := benchStore(b)

	b.ReportAllocs()

	for b.Loop() {
		sinkString = token.Value()
	}
}

func BenchmarkValueParallel(b *testing.B) {
	_, token := benchStore(b)

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		var s string
		for pb.Next() {
			s = token.Value()
		}

		sinkString = s
	})
}

// BenchmarkValueParallelWhileApplying reads while another goroutine applies a new version every millisecond, far
// more often than any credential is rotated.
func BenchmarkValueParallelWhileApplying(b *testing.B) {
	store, token := benchStore(b)
	ctx := quietContext()

	values := map[string]string{}
	for i := range 64 {
		values[fmt.Sprintf("KEY_%02d", i)] = "v"
	}

	stop := make(chan struct{})

	applier := future.Go(func() (struct{}, error) {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()

		for n := 2; ; n++ {
			select {
			case <-stop:
				return struct{}{}, nil
			case <-ticker.C:
				values["KEY_07"] = strconv.Itoa(n)
				store.Apply(ctx, strconv.Itoa(n), values)
			}
		}
	})

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		var s string
		for pb.Next() {
			s = token.Value()
		}

		sinkString = s
	})

	close(stop)

	_, _ = applier.Await()
}

// BenchmarkPairFromOneSnapshot is a database connection's read: a user and its password from one version.
func BenchmarkPairFromOneSnapshot(b *testing.B) {
	store, _ := benchStore(b)
	user := store.Follow("KEY_01", "")
	password := store.Follow("KEY_02", "")

	b.ReportAllocs()

	var u, p string

	for b.Loop() {
		snap := password.Current()
		u, p = user.ValueIn(snap), password.ValueIn(snap)
	}

	sinkString = u + p
}

// BenchmarkApply is the cost of applying a 64-key version with 16 followed keys, once per rotation.
func BenchmarkApply(b *testing.B) {
	store, _ := benchStore(b)
	ctx := quietContext()

	values := map[string]string{}
	for i := range 64 {
		values[fmt.Sprintf("KEY_%02d", i)] = "v"
	}

	b.ReportAllocs()

	n := 1
	for b.Loop() {
		n++
		values["KEY_07"] = strconv.Itoa(n)
		store.Apply(ctx, strconv.Itoa(n), values)
	}
}

// BenchmarkEnvutilString is reading the same credential from the environment on each use, for comparison.
func BenchmarkEnvutilString(b *testing.B) {
	b.Setenv("SECRETS_BENCH_TOKEN", "value-07-0123456789abcdef0123456789abcdef")

	ctx := context.Background()

	b.ReportAllocs()

	for b.Loop() {
		sinkString = envutil.String(ctx, "SECRETS_BENCH_TOKEN").ValueOrElse("")
	}
}

// BenchmarkLookupEnv is the bare os.LookupEnv under envutil, for comparison.
func BenchmarkLookupEnv(b *testing.B) {
	b.Setenv("SECRETS_BENCH_TOKEN", "value-07-0123456789abcdef0123456789abcdef")

	b.ReportAllocs()

	for b.Loop() {
		sinkString, _ = os.LookupEnv("SECRETS_BENCH_TOKEN")
	}
}
