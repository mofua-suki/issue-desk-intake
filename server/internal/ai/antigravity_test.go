package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAntigravityConsultationTransport(t *testing.T) {
	dir := t.TempDir()
	schema := filepath.Join(dir, "schema.json")
	if err := os.WriteFile(schema, []byte(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	const input = "合成の相談入力\n資料の二行目"
	const success = `{"event":"result","result":{"status":"SUCCESS","response":"確認済み","structured_output":{"text":"確認済み"},"usage":{"input_tokens":15,"output_tokens":2,"thinking_tokens":3,"cache_read_tokens":5}}}`
	for _, fixture := range []struct {
		name   string
		output string
		want   bool
	}{
		{"structured", strings.Join([]string{
			`{"event":"init"}`,
			`{"event":"step_update","step_update":{"step_type":"user_input"}}`,
			`{"event":"step_update","step_update":{"step_type":"agent_response"}}`,
			`{"event":"step_update","step_update":{"step_type":"checkpoint"}}`,
			`{"event":"step_update","step_update":{"step_type":"finish"}}`,
			success,
		}, "\n"), true},
		{"empty-success", `{"event":"result","result":{"status":"SUCCESS","response":"","structured_output":{"text":"途中"}}}`, false},
		{"error-with-partial", `{"event":"result","result":{"status":"ERROR","error":"authentication required","response":"partial","structured_output":{"text":"途中"}}}`, false},
		{"duplicate-terminal", success + "\n" + success, false},
		{"tool-event", `{"event":"step_update","step_update":{"step_type":"tool","tool_info":{"name":"view_file"}}}` + "\n" + success, false},
		{"unknown-event", `{"event":"future_event"}` + "\n" + success, false},
		{"unknown-step", `{"event":"step_update","step_update":{"step_type":"future_step"}}` + "\n" + success, false},
		{"subagent-payload", `{"event":"step_update","step_update":{"step_type":"agent_response","subagent_info":{}}}` + "\n" + success, false},
		{"denied-tool", `{"event":"result","result":{"status":"SUCCESS","response":"partial","structured_output":{"text":"途中"},"denied_actions":[{"action":"read_file"}]}}`, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			probes, calls, reservations := 0, 0, 0
			r := Runner{Antigravity: "isolated-antigravity", AntigravityLock: filepath.Join(dir, ".lock"), Execute: func(ctx context.Context, p ProcessRequest) (ProcessResult, error) {
				if p.Executable != "isolated-antigravity" {
					t.Fatalf("provider: %v", p.Executable)
				}
				if slices.Equal(p.Arguments, []string{"--check-auth"}) {
					probes++
					if reservations != 0 {
						t.Fatal("authentication probe ran after reservation")
					}
					return ProcessResult{Stdout: []byte(`{"status":"SUCCESS","response":"契約"}`)}, nil
				}
				calls++
				if reservations != 1 {
					t.Fatal("consultation ran without a reservation")
				}
				var event struct {
					Event   string `json:"event"`
					Message struct {
						Content string `json:"content"`
					} `json:"message"`
				}
				if err := json.Unmarshal([]byte(p.Input), &event); err != nil || event.Event != "user" || event.Message.Content != input {
					t.Fatalf("stream input: %v %v", event, err)
				}
				if slices.Contains(p.Arguments, input) || slices.Contains(p.Arguments, "--effort") {
					t.Fatalf("unexpected CLI input: %v", p.Arguments)
				}
				switch fixture.name {
				case "tool-event", "unknown-event", "unknown-step", "subagent-payload":
					if _, err := antigravityTerminal([]byte(fixture.output)); err == nil {
						t.Fatal("unsupported event was accepted after process exit")
					}
					first, _, _ := strings.Cut(fixture.output, "\n")
					p.OnLine(first)
					if ctx.Err() != context.Canceled {
						t.Fatal("unsupported event did not cancel the active process")
					}
				}
				return ProcessResult{Stdout: []byte(fixture.output)}, nil
			}}
			request := Request{Provider: "antigravity", Workspace: dir, Model: "gemini-3.8-flash-low", SchemaFile: schema, Input: input}
			request.BeforeCall = func() error {
				reservations++
				return nil
			}
			answer, err := r.Call(t.Context(), request)
			if (err == nil) != fixture.want || probes != 1 || calls != 1 || reservations != 1 {
				t.Fatalf("probes=%d calls=%d reservations=%d answer=%v error=%v", probes, calls, reservations, answer.Value, err)
			}
			if fixture.want && (answer.Value["text"] != "確認済み" || answer.Usage.OutputTokens == nil || *answer.Usage.OutputTokens != 5) {
				t.Fatalf("answer=%v usage=%+v", answer.Value, answer.Usage)
			}
		})
	}
}

func TestAntigravityConsultationAvailabilityPrecedesBudgetReservation(t *testing.T) {
	dir := t.TempDir()
	schema := filepath.Join(dir, "schema.json")
	if err := os.WriteFile(schema, []byte(`{"type":"object"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		code int
	}{{"authentication", 78}} {
		t.Run(tc.name, func(t *testing.T) {
			r := Runner{Antigravity: "isolated-antigravity", AntigravityLock: filepath.Join(dir, ".lock"), Execute: func(_ context.Context, p ProcessRequest) (ProcessResult, error) {
				if !slices.Equal(p.Arguments, []string{"--check-auth"}) {
					t.Fatalf("unexpected model invocation: %v", p.Arguments)
				}
				return ProcessResult{Code: tc.code}, nil
			}}
			_, err := r.Call(t.Context(), Request{
				Provider: "antigravity", Model: "gemini-3.8-flash-low", Workspace: dir, SchemaFile: schema,
				BeforeCall: func() error {
					t.Fatal("unavailable provider reserved the consultation budget")
					return nil
				},
			})
			var failure *Failure
			if !errors.As(err, &failure) || failure.Kind != "authentication" {
				t.Fatalf("wanted authentication failure, got %v", err)
			}
		})
	}
}

func TestAntigravityWaitingCallAcquiresReleasedLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), ".lock")
	holder := Runner{AntigravityLock: lockPath}
	lock, err := holder.lockAntigravity(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	waiter := Runner{AntigravityLock: lockPath}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		next, err := waiter.lockAntigravity(t.Context(), time.Second)
		if next != nil {
			next.Close()
		}
		result <- err
	}()
	<-started
	select {
	case err := <-result:
		lock.Close()
		t.Fatalf("waiter completed before release: %v", err)
	case <-time.After(75 * time.Millisecond):
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityLockCoversAuthenticationReservationAndExecution(t *testing.T) {
	dir := t.TempDir()
	schema := filepath.Join(dir, "schema.json")
	if err := os.WriteFile(schema, []byte(`{"type":"object"}`), 0600); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, ".lock")
	check := Runner{Antigravity: "check", AntigravityLock: lockPath, Execute: func(_ context.Context, _ ProcessRequest) (ProcessResult, error) {
		t.Fatal("status executed while another call held the profile lock")
		return ProcessResult{}, nil
	}}
	checkBusy := func() {
		t.Helper()
		if got := check.Status(t.Context(), "antigravity", dir); got.Reason != "busy" || got.Ready {
			t.Fatalf("status during active call: %+v", got)
		}
	}
	r := Runner{Antigravity: "consultation", AntigravityLock: lockPath, Execute: func(_ context.Context, p ProcessRequest) (ProcessResult, error) {
		checkBusy()
		if slices.Equal(p.Arguments, []string{"--check-auth"}) {
			return ProcessResult{Stdout: []byte(`{"status":"SUCCESS","response":"契約"}`)}, nil
		}
		return ProcessResult{Stdout: []byte(`{"event":"result","result":{"status":"SUCCESS","response":"回答","structured_output":{}}}`)}, nil
	}}
	request := Request{Provider: "antigravity", Model: "gemini-3.8-flash-low", Workspace: dir, SchemaFile: schema, BeforeCall: func() error {
		checkBusy()
		return nil
	}}
	if _, err := r.Call(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	lock, err := check.lockAntigravity(t.Context(), 0)
	if err != nil {
		t.Fatal("lock was not released:", err)
	}
	defer lock.Close()
	if other, err := r.lockAntigravity(t.Context(), 5*time.Millisecond); !errors.Is(err, errAntigravityInUse) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("lock wait did not expire as busy: %v", err)
	}
	request.BeforeCall = func() error {
		t.Fatal("timed-out call reserved the consultation budget")
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	if _, err := r.Call(ctx, request); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("competing call did not stop at its deadline: %v", err)
	}
}
