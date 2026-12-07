package update

import "testing"

func TestVersionCompatibility(t *testing.T) {
	a, err := ParseVersion("v1.3.0+202612071530")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseVersion("1.3.9")
	if err != nil {
		t.Fatal(err)
	}
	if !a.CompatibleWith(b) {
		t.Fatal("1.3.0 and 1.3.9 must be compatible")
	}
	c, err := ParseVersion("v1.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if a.CompatibleWith(c) {
		t.Fatal("1.3 and 1.4 must be incompatible")
	}
	if _, err := ParseVersion("latest"); err == nil {
		t.Fatal("latest must be unknown")
	}
}

func TestVersionOrderingUsesTimestampAfterSemver(t *testing.T) {
	a := mustVersion(t, "v1.3.0+202612071530")
	b := mustVersion(t, "v1.3.0+202612081530")
	if !(a.Compare(b) < 0) {
		t.Fatal("later timestamp must be newer")
	}
}

func TestParseVersionRejectsUnknownValues(t *testing.T) {
	for _, raw := range []string{"dev", "", "v1.3", "v1.3.0.1", "v1.3.0+20261207", "v1.3.0-rc1", " v1.3.0"} {
		if _, err := ParseVersion(raw); err == nil {
			t.Errorf("%q must be unknown", raw)
		}
	}
}

func TestVersionComparisonTable(t *testing.T) {
	cases := []struct {
		left, right string
		compare     int
		compatible  bool
	}{
		{"v1.3.0", "1.3.0", 0, true},
		{"v1.3.0", "v1.3.9", -1, true},
		{"v2.0.0", "v1.9.9", 1, false},
		{"v1.3.9", "v1.4.0", -1, false},
		{"v1.3.0+202612081530", "v1.3.0+202612071530", 1, true},
		{"v1.3.0", "v1.3.0+202612071530", -1, true},
		{"v1.3.0+202612071530", "v1.3.1", -1, true},
	}
	for _, c := range cases {
		left, right := mustVersion(t, c.left), mustVersion(t, c.right)
		if got := left.Compare(right); got != c.compare {
			t.Errorf("%s compared with %s = %d, want %d", c.left, c.right, got, c.compare)
		}
		if got := right.Compare(left); got != -c.compare {
			t.Errorf("%s compared with %s = %d, want %d", c.right, c.left, got, -c.compare)
		}
		if left.CompatibleWith(right) != c.compatible || right.CompatibleWith(left) != c.compatible {
			t.Errorf("compatibility of %s and %s must be %v", c.left, c.right, c.compatible)
		}
	}
}

func TestParseVersionOutput(t *testing.T) {
	output := "SSHVPN: CLI\n    Version: v1.3.0+202612071530\n    Branch: master\n"
	v, err := ParseVersionOutput(output)
	if err != nil {
		t.Fatal(err)
	}
	if v.Raw != "v1.3.0+202612071530" || v.Major != 1 || v.Minor != 3 || v.Patch != 0 || v.Timestamp != "202612071530" {
		t.Fatalf("unexpected version %+v", v)
	}
	if _, err := ParseVersionOutput("SSHVPN: CLI\n    Version: latest\n"); err == nil {
		t.Fatal("unknown version output must fail")
	}
	if _, err := ParseVersionOutput("command not found"); err == nil {
		t.Fatal("output without a Version line must fail")
	}
}

func mustVersion(t *testing.T, raw string) Version {
	t.Helper()
	v, err := ParseVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
