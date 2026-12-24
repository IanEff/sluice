package agent_test

import (
	"bytes"
	"testing"

	"github.com/ianeff/sluice/internal/agent"
)

func TestLiveRedactorLimit(t *testing.T) {
	t.Parallel()

	const marker = "\n[sluice: live copy stopped at 12 bytes; the transcript is saved when the turn ends]\n"
	cases := map[string]struct {
		secrets []string
		writes  []string
		want    string
	}{
		"Write when output stays within the limit copies all of it and no marker": {
			writes: []string{"0123456", "789ab"},
			want:   "0123456789ab",
		},
		"Write when output passes the limit copies up to it, then one marker line, and drops the rest": {
			writes: []string{"0123456789", "abcdef", "later output"},
			want:   "0123456789ab" + marker,
		},
		"Write when a key straddles the limit counts its redacted form and copies no part of the key": {
			secrets: []string{fixtureOpenAIKey},
			writes:  []string{"ab " + fixtureOpenAIKey + " tail"},
			want:    "ab [redacted" + marker,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var live bytes.Buffer
			l := agent.NewLiveRedactorForTest(&live, tc.secrets, 12)
			for _, w := range tc.writes {
				if n, err := l.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write(%q) = %d, %v; want %d, nil", w, n, err, len(w))
				}
			}
			l.Flush()
			if got := live.String(); got != tc.want {
				t.Errorf("live copy = %q, want %q", got, tc.want)
			}
		})
	}
}
