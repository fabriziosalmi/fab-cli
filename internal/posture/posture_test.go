package posture

import "testing"

func TestResolveDefaultAirgap(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	if got := Resolve(false); got != Airgap {
		t.Fatalf("expected %q, got %q", Airgap, got)
	}
}

func TestResolveOnlineFlagAndEnv(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	if got := Resolve(true); got != Online {
		t.Fatalf("expected %q with flag, got %q", Online, got)
	}

	t.Setenv("FAB_ONLINE", "1")
	if got := Resolve(false); got != Online {
		t.Fatalf("expected %q with FAB_ONLINE=1, got %q", Online, got)
	}
}

func TestCheckNetwork(t *testing.T) {
	if err := CheckNetwork(Airgap, "required"); err == nil {
		t.Fatal("expected airgap to block network=required")
	}
	if err := CheckNetwork(Online, "required"); err != nil {
		t.Fatalf("expected online to allow network=required, got %v", err)
	}
	if err := CheckNetwork(Airgap, "offline"); err != nil {
		t.Fatalf("expected airgap to allow network=offline, got %v", err)
	}
	if err := CheckNetwork(Airgap, "optional"); err != nil {
		t.Fatalf("expected airgap to allow network=optional, got %v", err)
	}
}
