package consultationai

import (
	"encoding/json"
	"issue-desk-intake/server/internal/consultations"
	"strings"
	"testing"
)

func TestConversationLimitContract(t *testing.T) {
	empty, err := json.Marshal(consultations.ConversationProjection{Messages: []any{Record{"role": "user", "text": ""}}, Omitted: []consultations.OmittedConversationReference{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		size      int
		wantError bool
	}{{80000 - len(empty), false}, {80001 - len(empty), true}} {
		_, _, err := conversationInput(Record{"messages": []any{Record{"role": "user", "text": strings.Repeat("あ", tc.size)}}})
		if (err != nil) != tc.wantError {
			t.Fatalf("size=%d err=%v", tc.size, err)
		}
	}
}
