package mask

import "testing"

// Scrubbable says whether Note would record a value: a caller that keeps values
// for a Scrubber relies on it.
func TestScrubbable_FollowsWhatNoteRecords(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		value string
		want  bool
	}{{"", false}, {"abc", false}, {"    ", false}, {"abcd", true}, {" abcd ", true}} {
		if got := Scrubbable(tc.value); got != tc.want {
			t.Errorf("Scrubbable(%q) = %v, want %v", tc.value, got, tc.want)
		}

		s := NewScrubber()
		s.Note(tc.value)

		line := "x " + tc.value + " y"
		if removed := s.Scrub(line) != line; removed != tc.want {
			t.Errorf("value %q: the scrubber removes it = %v, Scrubbable = %v", tc.value, removed, tc.want)
		}
	}
}

func TestScrubber_MarkOverflowedFailsClosed(t *testing.T) {
	t.Parallel()

	s := NewScrubber()
	if s.Overflowed() {
		t.Fatal("a new Scrubber is overflowed")
	}

	s.MarkOverflowed()

	if !s.Overflowed() {
		t.Error("MarkOverflowed did not set Overflowed")
	}

	var none *Scrubber

	none.MarkOverflowed() // a nil Scrubber is a valid no-op.
}
