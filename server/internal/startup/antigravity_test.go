package startup

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"issue-desk-intake/server/internal/ai"
)

func TestAntigravityConsultationStatusUsesPreviousProbe(t *testing.T) {
	calls := 0
	lockPath := filepath.Join(t.TempDir(), ".lock")
	app := &App{
		Config: &Config{Antigravity: "fixture", RuntimeDir: t.TempDir()},
		Runner: &ai.Runner{Antigravity: "fixture", AntigravityLock: lockPath, Execute: func(_ context.Context, request ai.ProcessRequest) (ai.ProcessResult, error) {
			calls++
			if len(request.Arguments) != 1 || request.Arguments[0] != "--check-auth" {
				t.Fatalf("unrecognized probe: %v", request.Arguments)
			}
			return ai.ProcessResult{Stdout: []byte(`{"status":"SUCCESS","response":"subscription"}`)}, nil
		}},
	}
	if status := app.consultationAntigravityRow(); calls != 0 || status["ready"] != nil {
		t.Fatalf("unmeasured: calls=%d status=%v", calls, status)
	}
	if err := app.refreshConsultationAntigravity(t.Context()); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := app.refreshConsultationAntigravity(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status := app.consultationAntigravityRow(); calls != 1 || status["ready"] != true {
		t.Fatalf("busy probe changed cached status: calls=%d status=%v", calls, status)
	}
}
