package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

func TestAllocateEndpointRulePriorityReservesActiveStagedRetiringAndKernel(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "toads")
	stateDir := filepath.Join(root, "state")
	if _, err := config.WriteTunnelConfig(configDir, endpointPriorityFixture("active", 53)); err != nil {
		t.Fatal(err)
	}
	stageDir := managedRoleStageDir(stateDir)
	if _, err := config.WriteTunnelConfig(stageDir, endpointPriorityFixture("staged", 54)); err != nil {
		t.Fatal(err)
	}
	stageBytes, err := os.ReadFile(managedRoleStagePath(stateDir, "staged"))
	if err != nil {
		t.Fatal(err)
	}
	if err := putManagedRoleAdd(stateDir, managedRoleAdd{
		OperationID:  strings.Repeat("a", 32),
		Role:         "staged",
		Zone:         "staged",
		ActivationID: strings.Repeat("b", 32),
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(stageBytes),
	}); err != nil {
		t.Fatal(err)
	}
	if err := putManagedRoleRetirement(stateDir, managedRoleRetirement{
		OperationID:  strings.Repeat("c", 32),
		Role:         "retiring",
		Zone:         "retiring",
		RulePriority: 55,
		ActivationID: strings.Repeat("b", 32),
		Generation:   1,
		ConfigSHA256: strings.Repeat("d", 64),
		Phase:        managedRoleRetiring,
	}); err != nil {
		t.Fatal(err)
	}

	manager := &Manager{
		configDir: configDir,
		stateDir:  stateDir,
		endpointRulePriorities: func(context.Context) ([]int, error) {
			return []int{52}, nil
		},
	}
	got, err := manager.allocateEndpointRulePriority(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != 56 {
		t.Fatalf("allocated priority %d, want 56", got)
	}
}

func TestAllocateEndpointRulePriorityDerivesLegacyRetirementFromSourceTOML(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "toads")
	stateDir := filepath.Join(root, "state")
	if _, err := config.WriteTunnelConfig(configDir, endpointPriorityFixture("retiring", 60)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "retiring.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := putManagedRoleRetirement(stateDir, managedRoleRetirement{
		OperationID:  strings.Repeat("a", 32),
		Role:         "retiring",
		Zone:         "retiring",
		ActivationID: strings.Repeat("b", 32),
		Generation:   1,
		ConfigSHA256: managedRoleConfigHash(data),
		Phase:        managedRoleRetiring,
	}); err != nil {
		t.Fatal(err)
	}
	used := make([]int, 8)
	for i := range used {
		used[i] = firstDynamicEndpointRulePriority + i
	}
	manager := &Manager{
		configDir: configDir,
		stateDir:  stateDir,
		endpointRulePriorities: func(context.Context) ([]int, error) {
			return used, nil
		},
	}
	got, err := manager.allocateEndpointRulePriority(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != 61 {
		t.Fatalf("allocated priority %d, want 61", got)
	}
}

func TestAllocateEndpointRulePriorityFailsClosedForUnknownRetirement(t *testing.T) {
	stateDir := t.TempDir()
	if err := putManagedRoleRetirement(stateDir, managedRoleRetirement{
		OperationID:  strings.Repeat("a", 32),
		Role:         "retiring",
		Zone:         "retiring",
		ActivationID: strings.Repeat("b", 32),
		Generation:   1,
		ConfigSHA256: strings.Repeat("d", 64),
		Phase:        managedRoleResourcesClean,
	}); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{
		stateDir: stateDir,
		endpointRulePriorities: func(context.Context) ([]int, error) {
			return nil, nil
		},
	}
	if _, err := manager.allocateEndpointRulePriority(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot determine endpoint priority") {
		t.Fatalf("expected fail-closed unknown retirement error, got %v", err)
	}
}

func endpointPriorityFixture(name string, priority int) *config.Config {
	return &config.Config{
		Name:           name,
		Protocol:       config.ProtocolAWG2,
		Interface:      "kk-" + name,
		Address:        []string{"10.0.0.2/32"},
		MTU:            1420,
		StateDir:       filepath.Join(os.TempDir(), "kikimora-endpoint-priority", name),
		Profiles:       []string{"default"},
		LeshyZone:      name,
		AWG2:           &config.AWG2Config{PrivateKey: "fixture-private", PeerPublicKey: "fixture-peer", Endpoint: "192.0.2.10:51820", AllowedIPs: []string{"0.0.0.0/0"}},
		EndpointPolicy: config.EndpointPolicy{RulePriority: priority},
	}
}
