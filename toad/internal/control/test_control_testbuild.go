//go:build kikimora_test_failpoints

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

// Test-only control methods are never added to Handshake capabilities and are
// never compiled into a release binary.
const testControlMethodName = "TestTriggerManagedRecovery"
const testControlSelectedRouteSnapshotMethod = "TestCaptureSelectedRouteSnapshot"

type testSelectedRouteSnapshot struct {
	Role                  string                  `json:"role"`
	ProductToadGeneration uint64                  `json:"product_toad_generation"`
	RouteGenerationBefore uint64                  `json:"route_generation_before"`
	Entries               []routing.SelectedRoute `json:"entries"`
	RouteGenerationAfter  uint64                  `json:"route_generation_after"`
}

// handleTestControlMethod routes the tagged test method into the real
// production recovery request path (R3 §5.3): the request must reach
// Manager.requestManagedSelectedRecovery -> the production recovery worker
// -> Engine.Recover -> the real RecoveryDriver. There is no second
// recovery implementation and no exported trigger variable.
func (m *Manager) handleTestControlMethod(_ context.Context, request Request) (handled bool, err error) {
	if request.Method != testControlMethodName && request.Method != testControlSelectedRouteSnapshotMethod {
		return false, nil
	}
	if request.Role == "" {
		return true, fmt.Errorf("%s requires a role", request.Method)
	}
	if request.Method == testControlMethodName {
		if !m.requestManagedSelectedRecovery(request.Role, "test-trigger") {
			return true, fmt.Errorf("managed recovery was not scheduled for role %q", request.Role)
		}
		return true, nil
	}
	return true, m.writeTestSelectedRouteSnapshot(request)
}

func (m *Manager) writeTestSelectedRouteSnapshot(request Request) error {
	if request.Profile != "row12-unfreeze-selected" && request.Profile != "row13-before-kill" {
		return fmt.Errorf("%s requires a supported capture label", testControlSelectedRouteSnapshotMethod)
	}
	dir := os.Getenv("KK_TEST_SELECTED_ROUTE_DIAGNOSTICS_DIR")
	if dir == "" {
		return fmt.Errorf("%s requires KK_TEST_SELECTED_ROUTE_DIAGNOSTICS_DIR", testControlSelectedRouteSnapshotMethod)
	}
	if m.selectedRoutes == nil {
		return fmt.Errorf("selected-route manager is unavailable")
	}
	productRole, ok := m.product.Role(request.Role)
	if !ok {
		return fmt.Errorf("role %q is not present in the product state", request.Role)
	}
	snapshot := testSelectedRouteSnapshot{
		Role:                  request.Role,
		ProductToadGeneration: productRole.ToadGeneration,
		RouteGenerationBefore: m.selectedRoutes.currentGeneration(request.Role),
		Entries:               m.selectedRoutes.RegistrySnapshot(request.Role),
	}
	snapshot.RouteGenerationAfter = m.selectedRoutes.currentGeneration(request.Role)
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal selected-route test snapshot: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create selected-route diagnostics directory: %w", err)
	}
	path := filepath.Join(dir, request.Profile+".json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write selected-route test snapshot: %w", err)
	}
	return nil
}
