package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"
	"time"
)

// The Antigravity CLI reads one user event from stdin. The argument vector stays
// bounded even when the consultation has hundreds of kilobytes of source material.
func antigravityInput(input string) string {
	event := struct {
		Event   string            `json:"event"`
		Message map[string]string `json:"message"`
	}{Event: "user", Message: map[string]string{"content": input}}
	data, _ := json.Marshal(event)
	return string(data) + "\n"
}

func (r *Runner) antigravityCommand(ctx context.Context, run Execute, schema []byte, request Request) (string, []string, error) {
	if r.Antigravity == "" {
		return "", nil, failed("authentication", "受付用のAntigravityが設定されていません", false)
	}
	if len(request.Images) != 0 {
		return "", nil, failed("format", "画像付きの相談では受付用Antigravityを選べません", false)
	}
	if err := r.antigravityReady(ctx, run, request.Workspace); err != nil {
		return "", nil, err
	}
	// The configured launcher is also used by the authentication probe.
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json",
		"--model", request.Model, "--sandbox", "--disable-slash-commands", "--json-schema", string(schema)}
	return r.Antigravity, args, nil
}

func antigravityEventProblem(event map[string]any) string {
	step := object(event["step_update"])
	if step["step_type"] == "tool" || step["tool_info"] != nil || step["subagent_info"] != nil {
		return "Antigravityが道具の使用を要求しました"
	}
	switch event["event"] {
	case "init", "result":
		return ""
	case "step_update":
		switch step["step_type"] {
		case "user_input", "agent_response", "checkpoint", "finish":
			return ""
		}
	}
	return "Antigravityが未対応のイベントを返しました"
}

func antigravityTerminal(data []byte) (map[string]any, error) {
	var terminal map[string]any
	for _, event := range events(data) {
		if problem := antigravityEventProblem(event); problem != "" {
			return nil, errors.New(problem)
		}
		if event["event"] != "result" {
			continue
		}
		if terminal != nil {
			return nil, errors.New("Antigravityの応答が重複しています")
		}
		terminal = object(event["result"])
		if terminal == nil {
			return nil, errors.New("Antigravityの応答が不正です")
		}
	}
	if terminal == nil {
		return nil, errors.New("Antigravityの応答がありません")
	}
	return terminal, nil
}

func antigravityAnswer(data []byte) ([]byte, error) {
	result, err := antigravityTerminal(data)
	if err != nil {
		return nil, failed("format", "Antigravityの応答の終端を確認できません", false)
	}
	if result["status"] != "SUCCESS" {
		// Include only the provider error field, never the submitted prompt or
		// a partially emitted response. The existing classifier redacts it.
		message, _ := result["error"].(string)
		return nil, exitFailure(ProcessResult{Stderr: []byte(message)})
	}
	response, _ := result["response"].(string)
	if strings.TrimSpace(response) == "" || object(result["structured_output"]) == nil {
		return nil, failed("format", "Antigravityの構造化回答を確認できません", false)
	}
	if denied, ok := result["denied_actions"].([]any); ok && len(denied) != 0 {
		return nil, failed("execution", "Antigravityの道具の使用が拒否されました", false)
	}
	return json.Marshal(result["structured_output"])
}

func measureAntigravity(rows []map[string]any) Usage {
	for _, row := range rows {
		if row["event"] != "result" {
			continue
		}
		result := object(row["result"])
		usage := object(result["usage"])
		calls := count(result["num_turns"])
		return Usage{
			Calls: calls, InputTokens: count(usage["input_tokens"]), OutputTokens: sumOutputTokens(usage),
			CacheReadTokens: count(usage["cache_read_tokens"]),
		}
	}
	return Usage{}
}

func sumOutputTokens(usage map[string]any) *int64 {
	output, thinking := count(usage["output_tokens"]), count(usage["thinking_tokens"])
	if output == nil || thinking == nil || *output > 9007199254740991-*thinking {
		return nil
	}
	total := *output + *thinking
	return &total
}

var errAntigravityInUse = errors.New("別の相談が受付用Antigravityを使用中です。時間をおいて再試行してください")

const antigravityLockWait = 13 * time.Second

func (r *Runner) lockAntigravity(ctx context.Context, wait time.Duration) (*os.File, error) {
	lock, err := os.OpenFile(r.AntigravityLock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, failed("execution", "受付用Antigravityの排他ロックを開けません", false)
	}
	acquired := false
	defer func() {
		if !acquired {
			_ = lock.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	try := func() error {
		return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err = try(); err == nil {
		acquired = true
		return lock, nil
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
		return nil, failed("execution", "受付用Antigravityの排他ロックを取得できません", false)
	}
	if wait == 0 {
		return nil, errAntigravityInUse
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, errAntigravityInUse
		case <-retry.C:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err = try(); err == nil {
				acquired = true
				return lock, nil
			}
			if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
				return nil, failed("execution", "受付用Antigravityの排他ロックを取得できません", false)
			}
		}
	}
}

func (r *Runner) antigravityReady(ctx context.Context, run Execute, cwd string) error {
	result, err := run(ctx, ProcessRequest{
		Executable: r.Antigravity,
		Arguments:  []string{"--check-auth"},
		Directory:  cwd,
		Timeout:    12 * time.Second,
	})
	if err != nil || result.Code != 0 || result.Truncated || !antigravityAuthResult(result.Stdout) {
		return failed("authentication", "受付用のAntigravityの認証を確認できません", false)
	}
	return nil
}

func antigravityAuthResult(data []byte) bool {
	// /usage prints one JSON envelope rather than an event when used as a CLI
	// built-in. A successful spawn alone does not prove subscription access.
	dec := json.NewDecoder(bytes.NewReader(data))
	var result struct {
		Status   string `json:"status"`
		Response string `json:"response"`
	}
	return dec.Decode(&result) == nil && result.Status == "SUCCESS" && strings.TrimSpace(result.Response) != ""
}
