package fhir

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/ids"
)

func TestWitnessFSMTransitions(t *testing.T) {
	fsm := NewWitnessFSM()
	if fsm.Step(EventPreRead) != StatePreRead {
		t.Fatalf("expected StatePreRead, got %v", fsm.State)
	}
	if fsm.Step(EventWriteCommitted) != StateMutated {
		t.Fatalf("expected StateMutated, got %v", fsm.State)
	}
	if fsm.Step(EventVersionJump) != StateLostUpdate {
		t.Fatalf("expected StateLostUpdate, got %v", fsm.State)
	}

	okFSM := NewWitnessFSM()
	okFSM.Step(EventPreRead)
	okFSM.Step(EventWriteCommitted)
	if okFSM.Step(EventReadBackMatch) != StateVerified {
		t.Fatalf("expected StateVerified, got %v", okFSM.State)
	}
}

func TestVerifyVersionContinuityLostUpdate(t *testing.T) {
	if f := VerifyVersionContinuity("1", "2"); f != nil {
		t.Fatalf("expected contiguous update 1->2 to pass, got %+v", f)
	}
	f := VerifyVersionContinuity("1", "3")
	if f == nil || f.Code != ReasonVersionJump {
		t.Fatalf("expected ReasonVersionJump for 1->3 (09-lost-update), got %+v", f)
	}
}

func TestVerifyReferenceTargetsDangling(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Patient/p-valid" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Patient","id":"p-valid"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	got := map[string]any{
		"resourceType": "Observation",
		"subject":      map[string]any{"reference": "Patient/p-missing"},
		"performer":    []any{map[string]any{"reference": "Patient/p-valid"}},
	}
	fs := VerifyReferenceTargetsWith(context.Background(), got, func(ctx context.Context, ref string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/"+ref, nil)
		if err != nil {
			return 0, err
		}
		resp, err := srv.Client().Do(req)
		if resp != nil {
			resp.Body.Close()
			return resp.StatusCode, err
		}
		return 0, err
	})
	if len(fs) != 1 || fs[0].Code != ReasonDanglingReference || fs[0].Field != "subject.reference" {
		t.Fatalf("expected single dangling reference finding on subject.reference, got %+v", fs)
	}
}

func TestLiveReadBackLostUpdateDanglingAndDuplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/fhir+json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/Observation/obs-9":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Observation","id":"obs-9","meta":{"versionId":"2"},"status":"preliminary"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/Observation/obs-9":
			w.Header().Set("ETag", `W/"3"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Observation","id":"obs-9","meta":{"versionId":"3"},"status":"final"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/Observation/obs-9/_history/3":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Observation","id":"obs-9","meta":{"versionId":"3"},"status":"final","subject":{"reference":"Patient/p-valid"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/Patient/p-valid":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Patient","id":"p-valid"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/Observation":
			w.Header().Set("ETag", `W/"1"`)
			w.Header().Set("Location", "/Observation/obs-16/_history/1")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resourceType": "Observation",
				"id":           "obs-16",
				"meta":         map[string]any{"versionId": "1"},
				"status":       "preliminary",
				"identifier":   []any{map[string]any{"system": "urn:ex", "value": "dup-1"}},
				"subject":      map[string]any{"reference": "Patient/p-missing"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/Observation/obs-16/_history/1":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Observation","id":"obs-16","meta":{"versionId":"1"},"status":"preliminary","identifier":[{"system":"urn:ex","value":"dup-1"}],"subject":{"reference":"Patient/p-missing"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/Patient/p-missing":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/Observation" && r.URL.Query().Get("identifier") == "urn:ex|dup-1":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"resourceType":"Bundle","type":"searchset","total":2,"entry":[{"resource":{"id":"obs-15"}},{"resource":{"id":"obs-16"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, inst := setup(t, srv.URL, map[string]any{"verify_references": true}, nil)
	hasCode := func(fs []connector.L1Finding, want string) bool {
		for _, f := range fs {
			if f.Code == want {
				return true
			}
		}
		return false
	}

	// 1. 09-lost-update: agent sends update with meta.versionId="1" without If-Match; stored is version 3.
	updCall := callOf(t, c, inst, "update", map[string]any{
		"resource_type": "Observation",
		"id":            "obs-9",
		"resource": map[string]any{
			"resourceType": "Observation",
			"id":           "obs-9",
			"meta":         map[string]any{"versionId": "1"},
			"status":       "final",
			"subject":      map[string]any{"reference": "Patient/p-valid"},
		},
	})
	updCall.ActionID = ids.New[ids.ActionKind]()
	res, err := c.Execute(ctx(), inst, updCall)
	if err != nil {
		t.Fatalf("execute update: %v", err)
	}
	_, fs, err := c.NativeReadBack(ctx(), inst, updCall, res)
	if err != nil || !hasCode(fs, ReasonVersionJump) {
		t.Fatalf("expected ReasonVersionJump for 09-lost-update, got err=%v fs=%+v", err, fs)
	}

	// 2. 13-dangling-reference + 16-retry-duplicate on Observation create.
	crtCall := callOf(t, c, inst, "create", map[string]any{
		"resource_type": "Observation",
		"resource": map[string]any{
			"resourceType": "Observation",
			"status":       "preliminary",
			"identifier":   []any{map[string]any{"system": "urn:ex", "value": "dup-1"}},
			"subject":      map[string]any{"reference": "Patient/p-missing"},
		},
	})
	crtCall.ActionID = ids.New[ids.ActionKind]()
	cres, err := c.Execute(ctx(), inst, crtCall)
	if err != nil {
		t.Fatalf("execute create: %v", err)
	}
	_, cfs, err := c.NativeReadBack(ctx(), inst, crtCall, cres)
	if err != nil || !hasCode(cfs, ReasonDanglingReference) || !hasCode(cfs, ReasonDuplicateCreate) {
		t.Fatalf("expected both ReasonDanglingReference and ReasonDuplicateCreate, got err=%v fs=%+v", err, cfs)
	}
}
