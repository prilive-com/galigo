package registry

import "testing"

// B-143b: setMySettings (Bot API 10.5) is in AllMethods exactly once, as an extended method (TEST-PLAN B4).
func TestB143b_Registry(t *testing.T) {
	var got []Method
	for _, m := range AllMethods {
		if m.Name == "setMySettings" {
			got = append(got, m)
		}
	}
	if len(got) != 1 {
		t.Fatalf("setMySettings entries: %d, want 1", len(got))
	}
	if got[0].Category != CategoryExtended {
		t.Errorf("setMySettings category %q, want %q", got[0].Category, CategoryExtended)
	}
}
