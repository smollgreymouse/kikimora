package control

import "testing"

// A subscriber is pushed a snapshot only when the subscription fingerprint
// moves. The UI closes every mutation gate on the readiness flags, so each one
// it gates on has to move the fingerprint. Without that a client that
// reconnects during a core startup (the UI dials again within a second of the
// restart) is held on the early snapshot, where startup and the route
// authority are not ready yet, and never learns that they became ready: the
// core moved on, the fingerprint did not, no frame was sent. R8A, W6.7 row 12
// on the lab VM 2026-12-12: after the second staged-add promotion the UI sat
// on revision 7 ("startup_ready":false) while the core reached revision 16,
// and "Создать профиль" stayed disabled.
func TestSubscriptionFingerprintMovesWithTheMutationGates(t *testing.T) {
	base := Snapshot{
		CoreState: "Ready", AggregateState: "Stopped", ActiveProfile: "default",
		Profiles: []string{"default"}, UnderlaySummary: "enp0s3 · 192.168.1.51",
	}
	baseFingerprint := subscriptionFingerprint(base)
	for _, testCase := range []struct {
		name   string
		mutate func(*Snapshot)
	}{
		{"startup ready", func(s *Snapshot) { s.StartupReady = true }},
		{"route authority ready", func(s *Snapshot) { s.RouteAuthorityReady = true }},
		{"mode transition", func(s *Snapshot) { s.ModeTransition = "bypass-to-managed" }},
		{"mode generation", func(s *Snapshot) { s.ModeGeneration = 2 }},
		{"composition transition", func(s *Snapshot) {
			s.CompositionTransition = CompositionTransitionSnapshot{Active: true, From: "default", To: "work"}
		}},
		{"managed mode", func(s *Snapshot) { s.ManagedMode = true }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			changed := base
			testCase.mutate(&changed)
			if subscriptionFingerprint(changed) == baseFingerprint {
				t.Fatalf("a %s change must move the subscription fingerprint", testCase.name)
			}
		})
	}
}
