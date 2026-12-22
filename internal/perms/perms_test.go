package perms

import (
	"strings"
	"testing"
)

func TestCheckListsSomethingAndRendersPlainly(t *testing.T) {
	items := Check()
	if len(items) == 0 {
		t.Fatal("empty checklist")
	}
	for _, it := range items {
		if it.ID == "" || it.Name == "" || it.Why == "" || it.Status == "" {
			t.Errorf("incomplete item: %+v", it)
		}
	}
	out := Render(items)
	if !strings.Contains(out, "allow each one yourself") || !strings.Contains(out, "needed for:") {
		t.Errorf("render: %s", out)
	}
	if got := Summary(items); len(got) != len(items) {
		t.Errorf("summary: %v", got)
	}
}

func TestNeededOnlyReturnsMissing(t *testing.T) {
	got := Needed([]Item{{ID: "a", Status: Granted}, {ID: "b", Status: Missing}, {ID: "c", Status: OnUse}})
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("%v", got)
	}
}
