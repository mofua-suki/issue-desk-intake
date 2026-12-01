package startup

import (
	"reflect"
	"testing"

	"issue-desk-intake/server/internal/consultations"
)

func TestConsultationParentReconcilePeriodic(t *testing.T) {
	f := newSplitCycleFixture(t)
	p := consultations.Record{"id": splitParent, "project": "owner/target", "status": "draft", "revision": 0, "consultationChildren": []any{splitChild}, "consultationParts": []any{"part"}}
	c := consultations.Record{"id": splitChild, "project": "owner/target", "parentConsultation": splitParent, "status": "submitted", "issue": consultations.Record{"number": 5}}
	f.put(t, p)
	f.put(t, c)
	before := f.get(t, splitChild)
	if err := f.app.reconcileSplitParents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, splitParent); got["status"] != "submitted" {
		t.Fatalf("parent=%v", got)
	}
	if got := f.get(t, splitChild); !reflect.DeepEqual(got, before) {
		t.Fatalf("child=%v", got)
	}
	if err := f.app.reconcileSplitParents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.updates(t); !reflect.DeepEqual(got, map[string]int{splitParent: 1}) {
		t.Fatalf("updates=%v", got)
	}
}
