package processor

import "testing"

func TestNonNilStringsNeverNil(t *testing.T) {
	if nonNilStrings(nil) == nil {
		t.Fatal("nil slice would be stored as NULL in calls.sip_call_ids (NOT NULL)")
	}
	if got := nonNilStrings([]string{"a"}); len(got) != 1 || got[0] != "a" {
		t.Fatalf("%v", got)
	}
}
