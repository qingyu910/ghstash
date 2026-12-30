package win32

import "testing"

func TestRecycleOperationFlagsSafety(t *testing.T) {
	f := RecycleOperationFlags()
	if f&forbiddenFofNoConfirmation != 0 {
		t.Fatal("安全违规：回收站 Flags 含有 FOF_NOCONFIRMATION")
	}
	if f&forbiddenFofSilent != 0 {
		t.Fatal("安全违规：回收站 Flags 含有 FOF_SILENT")
	}
	want := fofAllowUndo | fofNoConfirmMkdir | fofNoConnectedElements
	if f != want {
		t.Fatalf("Flags = 0x%X, want 0x%X", f, want)
	}
}
