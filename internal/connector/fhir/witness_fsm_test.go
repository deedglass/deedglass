package fhir

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
