package consultationai

import (
	"strings"
	"testing"
)

// 受付AIが要求できる予約名の参照資料は、すべて固定指示で案内する。案内の無い予約名は1週間に1回も
// 要求されず、そこにある規則（docs/intake-skill-details.md など）が受付AIに届いていなかった。
// 別名（docs/intake-skill-details.md）は、案内した名前と同じ資料を指す。
func TestReservedReferenceNamesAreGuidedByInstructions(t *testing.T) {
	for name := range referenceNames {
		if !strings.Contains(instructions, name) {
			t.Errorf("固定指示に予約名 %s の案内がありません", name)
		}
	}
}
