//go:build !linux

package control

import (
	"context"
	"fmt"
	"os"
	"time"
)

func startLeshyStartupGate(ctx context.Context, _ string, _ *Manager) (<-chan error, error) {
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		done <- nil
		close(done)
	}()
	return done, nil
}

func waitForLeshyStartup(string, time.Duration) error {
	return fmt.Errorf("the Leshy startup gate is supported only on Linux")
}

func waitForCoreStartupBarrier(string, time.Duration) error {
	return fmt.Errorf("the Core startup barrier is supported only on Linux")
}

func leshyUnitJob() (id, jobType string, active bool, err error) {
	return "", "", false, fmt.Errorf("Leshy systemd unit jobs are supported only on Linux")
}

func platformReadLeshyServiceIdentity() (leshyServiceIdentity, error) {
	return leshyServiceIdentity{}, fmt.Errorf("Leshy systemd identity is supported only on Linux")
}

func platformReadLeshyProcessIdentity(int) (StartupLeshyProcessIdentity, error) {
	return StartupLeshyProcessIdentity{}, fmt.Errorf("Leshy process identity is supported only on Linux")
}

func platformReadStartupFileIdentity(path string, requireRootOwned bool) (startupFileIdentity, error) {
	if requireRootOwned {
		return startupFileIdentity{}, fmt.Errorf("root-controlled startup file identity is supported only on Linux")
	}
	info, err := os.Stat(path)
	if err != nil {
		return startupFileIdentity{}, err
	}
	digest, err := fileSHA256(path)
	if err != nil {
		return startupFileIdentity{}, err
	}
	return startupFileIdentity{SHA256: digest, Size: info.Size(), Mode: info.Mode(), ModTime: info.ModTime()}, nil
}

func platformVerifyLeshyProcessIdentity(int, string, string) error {
	return fmt.Errorf("Leshy process identity is supported only on Linux")
}

func platformReloadLeshyForStartupRecovery(context.Context, *leshyReloadPermit, func(string, string, string) error) error {
	return fmt.Errorf("Leshy startup recovery reload is supported only on Linux")
}

func platformReloadLeshyForStartupRecoveryObserved(context.Context, *leshyReloadPermit, func(string, string, string) error, StartupLeshyObserver, func(string, string) (bool, error)) error {
	return fmt.Errorf("Leshy startup recovery reload is supported only on Linux")
}

func platformStartupRecoveryOldInvocation(leshyServiceIdentity) (string, error) {
	return "", fmt.Errorf("Leshy startup recovery is supported only on Linux")
}

func platformAwaitLeshyStartupRecovery(context.Context, *leshyReloadPermit, func(string, string, string) error, StartupLeshyObserver, func(string, string) (bool, error)) error {
	return fmt.Errorf("Leshy startup recovery wait is supported only on Linux")
}
