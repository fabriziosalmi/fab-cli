package names

import "testing"

func TestCheck(t *testing.T) {
	for _, ok := range []string{"a", "net.tls.expiry", "l0-git", "v1_2", "Tool"} {
		if err := Check("name", ok); err != nil {
			t.Error(err)
		}
	}
	for _, bad := range []string{"", " ", "a b", "-x", ".x", "a\n", "a\nb", "a\tb", "$(id)", "`id`", "a;b", "a)b", "a'b", `a"b`, "a/b", "é", "a*"} {
		if Check("name", bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
