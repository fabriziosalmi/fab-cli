package knowledge

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRetrievalEval measures the search on questions written by people who had
// never seen the knowledge base (blind.json of fabgpt-faq). It needs that
// checkout, so it only runs on request:
//
//	make eval FAQ=../fabgpt-faq
//
// The tuning sets are in2, en2 and out2. The sets in, en and out are held out:
// FAB_EVAL_HELDOUT=1 adds them. Do not tune the ranking on their results.
func TestRetrievalEval(t *testing.T) {
	dir := os.Getenv("FAB_EVAL_FAQ")
	if dir == "" {
		t.Skip("set FAB_EVAL_FAQ to a fabgpt-faq checkout")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "blind.json"))
	if err != nil {
		t.Fatal(err)
	}
	var blind struct {
		Sets map[string][]struct {
			Q  string   `json:"q"`
			OK []string `json:"ok"`
		} `json:"sets"`
	}
	if err := json.Unmarshal(raw, &blind); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if _, err := SyncFromLocal(dir, target); err != nil {
		t.Fatal(err)
	}
	store, err := LoadStore(target)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, e := range store.Entries {
		known[e.Slug] = true
	}

	rng := rand.New(rand.NewSource(7))
	sets := []string{"in2", "en2", "out2"}
	if os.Getenv("FAB_EVAL_HELDOUT") == "1" {
		sets = append(sets, "in", "en", "out")
	}
	verbose := os.Getenv("FAB_EVAL_VERBOSE")
	for _, name := range sets {
		var answerable, top1, top3, fused1, served, wrong, unanswerable, answered int
		for _, item := range blind.Sets[name] {
			ok := item.OK
			if len(ok) > 0 && !slices.ContainsFunc(ok, func(id string) bool { return known[id] }) {
				t.Errorf("%s: no synced entry among the right ones for %q: %v", name, item.Q, ok)
			}
			var got []string
			matches := store.Search(item.Q, false, 3)
			for _, m := range matches {
				got = append(got, m.Slug)
			}
			confident := len(matches) > 0 && matches[0].Confident
			if len(ok) == 0 {
				unanswerable++
				if confident {
					answered++
				}
				if verbose == name {
					t.Logf("- %-70s -> %s", item.Q, strings.Join(got, ", "))
				}
				continue
			}
			answerable++
			if m := store.Search(fuse(rng, item.Q), false, 1); len(m) > 0 && slices.Contains(ok, m[0].Slug) {
				fused1++
			}
			if confident {
				if slices.Contains(ok, got[0]) {
					served++
				} else {
					wrong++
				}
			}
			switch i := slices.IndexFunc(got, func(id string) bool { return slices.Contains(ok, id) }); {
			case i == 0:
				top1++
				top3++
			case i > 0:
				top3++
			}
			if verbose == name && (len(got) == 0 || !slices.Contains(ok, got[0])) {
				t.Logf("x %-70s -> %s | want %s", item.Q, strings.Join(got, ", "), strings.Join(ok, ", "))
			}
		}
		t.Logf("%-5s right first %d, right in three %d of %d, right first with two words typed as one %d | stated as the answer: right %d, wrong %d | no answer exists but one is stated: %d/%d",
			name, top1, top3, answerable, fused1, served, wrong, answered, unanswerable)
	}
}

// fuse drops one of the spaces of q.
func fuse(rng *rand.Rand, q string) string {
	w := strings.Fields(q)
	if len(w) < 2 {
		return q
	}
	i := rng.Intn(len(w) - 1)
	return strings.Join(w[:i+1], " ") + strings.Join(w[i+1:], " ")
}
