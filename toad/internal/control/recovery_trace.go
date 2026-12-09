package control

import (
	"fmt"
	"os"
	"time"
)

// recoveryTrace is an opt-in diagnostic for the isolated VM recovery harness.
// It remains silent in normal product runs.
func recoveryTrace(format string, args ...any) {
	if os.Getenv("KIKIMORA_TEST_RECOVERY_TRACE") != "1" {
		return
	}
	values := append([]any{time.Now().UTC().Format(time.RFC3339Nano)}, args...)
	fmt.Fprintf(os.Stderr, "%s [recovery-trace] "+format+"\n", values...)
}

func recoveryProcessPID(process Process) int {
	if withPID, ok := process.(interface{ PID() int }); ok {
		return withPID.PID()
	}
	return 0
}
