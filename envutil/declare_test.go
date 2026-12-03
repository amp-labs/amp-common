package envutil

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

const secretValue = "sk_live_abcdefghijklmnop123456"

func TestDeclareReturnsTheNameAndRegistersIt(t *testing.T) {
	t.Parallel()

	name := Declare("POC_DECLARED_URL", Description("Where the thing lives."), Example("https://example.com"))
	if name != "POC_DECLARED_URL" {
		t.Fatalf("Declare returned %q", name)
	}

	var got *Var

	for _, v := range Declared() {
		if v.Name == name {
			got = &v
		}
	}

	if got == nil || got.Description != "Where the thing lives." || got.Example != "https://example.com" {
		t.Fatalf("not registered as declared: %+v", got)
	}

	if !strings.Contains(got.Where, "declare_test.go:") {
		t.Fatalf("Where should name the declaring line, got %q", got.Where)
	}
}

func TestDeclaringTwiceMergesAndSensitiveWins(t *testing.T) {
	t.Parallel()

	Declare("POC_TWICE", Description("first"))
	Declare("POC_TWICE", Sensitive())

	if !IsSensitive("POC_TWICE") {
		t.Fatal("a later Sensitive should stick")
	}

	for _, v := range Declared() {
		if v.Name == "POC_TWICE" && v.Description != "first" {
			t.Fatalf("description lost in the merge: %+v", v)
		}
	}
}

func TestSensitiveValuesNeverRecorded(t *testing.T) {
	key := Declare("POC_SECRET_KEY", Sensitive())
	t.Setenv(key, secretValue)
	t.Setenv("POC_PLAIN", "hello")

	EnableRecording(true)
	defer EnableRecording(false)

	var observed []ValueReadEvent

	unregister := RegisterObserver(func(e ValueReadEvent) { observed = append(observed, e) })
	defer unregister()

	ctx := context.Background()
	_ = String(ctx, key).ValueOrElse("")
	_ = String(ctx, "POC_PLAIN").ValueOrElse("")

	events := CollectRecordingEvents(true)
	for _, list := range [][]ValueReadEvent{events, observed} {
		var sawSecret, sawPlain bool

		for _, e := range list {
			switch e.Key {
			case key:
				sawSecret = true

				if e.Value != "" || !e.Sensitive || !e.IsSet {
					t.Fatalf("sensitive event should be set, marked and empty: %+v", e)
				}
			case "POC_PLAIN":
				sawPlain = e.Value == "hello"
			}
		}

		if !sawSecret || !sawPlain {
			t.Fatalf("expected both reads, got %+v", list)
		}
	}
}

func TestSensitiveParseErrorsWithholdTheValue(t *testing.T) {
	key := Declare("POC_SECRET_PORT", Sensitive())
	t.Setenv(key, secretValue)

	_, err := Int[int](context.Background(), key).Value()
	if err == nil {
		t.Fatal("expected a parse error")
	}

	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("error leaks the value: %v", err)
	}

	if !errors.Is(err, strconv.ErrSyntax) || !errors.Is(err, ErrBadEnvVar) {
		t.Fatalf("errors.Is should still see the parse error: %v", err)
	}

	if s := Int[int](context.Background(), key).String(); strings.Contains(s, secretValue) {
		t.Fatalf("String leaks the value: %s", s)
	}

	// an undeclared variable keeps today's behavior, value and all
	t.Setenv("POC_PLAIN_PORT", "nope")

	_, err = Int[int](context.Background(), "POC_PLAIN_PORT").Value()
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("plain variables should be unchanged: %v", err)
	}
}

func TestSensitiveStringRedacted(t *testing.T) {
	key := Declare("POC_SECRET_STRING", Sensitive())
	t.Setenv(key, secretValue)

	if s := String(context.Background(), key).String(); s != key+"="+redacted {
		t.Fatalf("got %q", s)
	}
}

func TestHandlerListsNamesNeverValues(t *testing.T) {
	key := Declare("POC_HANDLER_SECRET", Sensitive(), Description("A secret."))
	t.Setenv(key, secretValue)
	t.Setenv("POC_UNDECLARED", secretValue)
	Declare("POC_HANDLER_UNSET", Unit("seconds"))

	_ = String(context.Background(), key).ValueOrElse("")
	_ = String(context.Background(), "POC_UNDECLARED").ValueOrElse("")

	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/env", nil))

	body := rec.Body.String()
	if strings.Contains(body, secretValue) {
		t.Fatalf("handler leaks a value: %s", body)
	}

	var got []Status

	err := json.Unmarshal(rec.Body.Bytes(), &got)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]Status{
		key:                 {Declared: true, Set: true, Read: true},
		"POC_UNDECLARED":    {Declared: false, Set: true, Read: true},
		"POC_HANDLER_UNSET": {Declared: true, Set: false, Read: false},
	}

	for _, s := range got {
		w, ok := want[s.Name]
		if !ok {
			continue
		}

		if s.Declared != w.Declared || s.Set != w.Set || s.Read != w.Read {
			t.Fatalf("%s: got %+v", s.Name, s)
		}

		delete(want, s.Name)
	}

	if len(want) > 0 {
		t.Fatalf("missing from the listing: %v", want)
	}
}
