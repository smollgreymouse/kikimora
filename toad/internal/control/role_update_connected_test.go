package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// The driver models replacement and validation without a VPN or kernel changes.
// The real transaction still writes the configuration and its undo journal.
type connectedEditDriver struct {
	*managedSequenceDriver
	rejectFirst bool
	endpoints   []string
}

func (d *connectedEditDriver) Park(context.Context, string) error {
	return d.record(core.RecoveryPark)
}

func (d *connectedEditDriver) ObserveRestoration(context.Context, string) error {
	return d.record(core.RecoveryObserveRestore)
}

func (d *connectedEditDriver) ReloadConfig(_ context.Context, role string) error {
	if err := d.record(core.RecoveryReloadConfig); err != nil {
		return err
	}
	cfg, err := config.Load(filepath.Join(d.manager.configDir, role+".toml"))
	if err != nil {
		return err
	}
	d.endpoints = append(d.endpoints, cfg.AWG2.Endpoint)
	if d.rejectFirst && len(d.endpoints) == 1 {
		return errReloadRefused
	}
	if !d.manager.product.BeginToadGeneration(role) {
		return errors.New("cannot begin replacement generation")
	}
	generation := uint64(10 + len(d.endpoints))
	return proveConnectedEditGeneration(d.manager, role, generation)
}

func proveConnectedEditGeneration(manager *Manager, role string, generation uint64) error {
	if !manager.product.ObserveToad(role, toadctl.Snapshot{
		Generation: generation, Revision: 1, State: "online", RouteReady: true,
	}) {
		return errors.New("replacement snapshot rejected")
	}
	token, ok := manager.product.BeginValidation(role)
	if !ok || !manager.product.CompleteValidation(token, toadctl.ValidationResult{Healthy: true, State: "ready"}) {
		return errors.New("replacement validation rejected")
	}
	return nil
}

func TestUpdateConnectedRoleReplacesOrRestoresConfiguration(t *testing.T) {
	for _, reject := range []bool{false, true} {
		name := "commit"
		if reject {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			manager, _ := editableManager(t, "awg")
			manager.monitorCancel()
			manager.mu.Lock()
			manager.suspended = true
			manager.roles["lab"].enabled = true
			manager.stateDir = t.TempDir()
			manager.mu.Unlock()
			if err := manager.product.SetRoleDesired(context.Background(), "lab", true); err != nil {
				t.Fatal(err)
			}
			manager.applyUnderlayChange(netstate.Change{
				Snapshot: netstate.Snapshot{Epoch: 1, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}},
				Reason:   netstate.ChangeInitial,
			})
			if err := proveConnectedEditGeneration(manager, "lab", 10); err != nil {
				t.Fatal(err)
			}
			driver := &connectedEditDriver{managedSequenceDriver: &managedSequenceDriver{manager: manager}, rejectFirst: reject}
			manager.SetRecoveryDriver(driver)
			path := filepath.Join(manager.configDir, "lab.toml")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			err = manager.UpdateRole(context.Background(), RolePatch{
				Role: "lab", DisplayName: patchString("Новая роль"),
				AWG: &AWGRolePatch{Endpoint: patchString("other.example.com:51820")},
			})
			if reject && !errors.Is(err, errReloadRefused) || !reject && err != nil {
				t.Fatalf("UpdateRole = %v, reject = %v", err, reject)
			}
			if len(driver.endpoints) == 0 || driver.endpoints[0] != "other.example.com:51820" {
				t.Fatalf("candidate was not loaded: %v", driver.endpoints)
			}
			stored, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if reject {
				after, err := os.ReadFile(path)
				if err != nil || string(after) != string(before) {
					t.Fatalf("original bytes were not restored: %v", err)
				}
				if len(driver.endpoints) != 2 || driver.endpoints[1] != "vpn.example.com:51820" {
					t.Fatalf("original configuration was not reloaded: %v", driver.endpoints)
				}
			} else if len(driver.endpoints) != 1 || stored.AWG2.Endpoint != "other.example.com:51820" || stored.DisplayName != "Новая роль" {
				t.Fatalf("candidate was not committed: %+v, %v", stored, driver.endpoints)
			}
			product, ok := manager.product.Role("lab")
			if !ok || product.ToadGeneration <= 10 || product.State != core.RoleReady || !product.Validation.Healthy {
				t.Fatalf("replacement was not proven: %+v", product)
			}
			if manager.Snapshot().RoleConfigUpdate != "" {
				t.Fatal("configuration update gate remains active")
			}
			if _, exists, err := readRoleConfigUpdateJournal(manager.stateDir); err != nil || exists {
				t.Fatalf("update journal remains: exists=%v err=%v", exists, err)
			}
		})
	}
}
