package knowledge

import "testing"

func TestAsksMeaning(t *testing.T) {
	for q, want := range map[string]bool{
		"cos'è un container":               true,
		"come funziona un certificato tls": true,
		"how does dns work":                true,
		"how do merge requests work":       true,
		"a cosa serve shellcheck":          true,
		"perché si usa rsync":              true,
		"what are embeddings":              true,
		"what are ai agents?":              true,
		"what is rsync":                    true,
		"how does ocr recognize letters":   true,
		"che differenza c'è tra tcp e udp": true,
		"differenza tra tar e zip":         true,
		"tcp vs udp":                       true,
		"embeddings, what are they":        true,
		// These are about a machine.
		"how do i compress a video":        false,
		"how does my disk look":            false,
		"what is using port 3000":          false,
		"what are my open ports":           false,
		"what's wrong":                     false,
		"come comprimo un video":           false,
		"why is my disk full":              false,
		"what is taking up all that space": false,
	} {
		if AsksMeaning(q) != want {
			t.Errorf("AsksMeaning(%q) = %v", q, !want)
		}
	}
}
