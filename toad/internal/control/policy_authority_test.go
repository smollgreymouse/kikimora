package control

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPolicyAuthorityBlockersClearOnlyTheirProofOwner(t *testing.T) {
	manager := newProfileTestManager(t, &fakeLauncher{}, "one")

	manager.mu.Lock()
	manager.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, "one", "source policy for one is unproved")
	manager.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, "two", "source policy for two is unproved")
	manager.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition", "profile composition is unproved")
	manager.clearPolicyAuthorityBlockerLocked(policyAuthoritySourcePolicy, "one")
	if got := len(manager.policyAuthorityBlockers); got != 2 {
		manager.mu.Unlock()
		t.Fatalf("clearing one owner left %d blockers, want 2", got)
	}
	manager.clearPolicyAuthorityDomainAfterProofLocked(policyAuthoritySourcePolicy)
	if got := len(manager.policyAuthorityBlockers); got != 1 {
		manager.mu.Unlock()
		t.Fatalf("source-policy proof left %d blockers, want only profile composition", got)
	}
	if _, exists := manager.policyAuthorityBlockers[policyAuthorityBlockerKey{
		Domain: policyAuthorityProfileComposition,
		Owner:  "composition",
	}]; !exists {
		manager.mu.Unlock()
		t.Fatal("source-policy proof cleared the profile-composition blocker")
	}
	if manager.policyAuthorityError != "profile composition is unproved" {
		manager.mu.Unlock()
		t.Fatalf("visible blocker = %q, want the remaining profile-composition reason", manager.policyAuthorityError)
	}
	if manager.routeAuthorityReadyLocked() {
		manager.mu.Unlock()
		t.Fatal("route authority opened while an independent blocker remained")
	}
	manager.mu.Unlock()
}

func TestReprovePolicyAuthorityClearsOnlySourcePolicyBlockers(t *testing.T) {
	dir := t.TempDir()
	manager := newProfileTestManager(t, &fakeLauncher{}, "one")
	if err := manager.SetRuntimePaths(RuntimePaths{
		LeshyConfig:   filepath.Join(dir, "leshy", "config.toml"),
		RoutingDir:    filepath.Join(dir, "routing"),
		BypassConfig:  filepath.Join(dir, "leshy", "bypass.conf"),
		RoleStateRoot: filepath.Join(dir, "state", "toads"),
		SecretsDir:    filepath.Join(dir, "secrets"),
	}); err != nil {
		t.Fatal(err)
	}
	manager.SetLeshyReloadHook(func(context.Context) error { return nil })

	manager.mu.Lock()
	manager.quarantinePolicyAuthorityLocked(policyAuthoritySourcePolicy, "one", "source policy is unproved")
	manager.quarantinePolicyAuthorityLocked(policyAuthorityProfileComposition, "composition", "profile composition is unproved")
	manager.mu.Unlock()

	if err := manager.ReprovePolicyAuthority(context.Background()); err != nil {
		t.Fatalf("ReprovePolicyAuthority: %v", err)
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if got := len(manager.policyAuthorityBlockers); got != 1 {
		t.Fatalf("reproof left %d blockers, want the profile-composition blocker", got)
	}
	if _, exists := manager.policyAuthorityBlockers[policyAuthorityBlockerKey{
		Domain: policyAuthorityProfileComposition,
		Owner:  "composition",
	}]; !exists {
		t.Fatal("source-policy reproof cleared the profile-composition blocker")
	}
	if manager.policyAuthorityError != "profile composition is unproved" {
		t.Fatalf("visible blocker = %q, want the remaining profile-composition reason", manager.policyAuthorityError)
	}
}
