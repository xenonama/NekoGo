package main

import "testing"

// The bundled core was renamed nekobox_core -> nekogo_core. The core
// server's allowlist and connection classifier must recognise both names
// for one transition release, because old installs and configs still use
// the legacy one.
func TestAllowedExtraProcessBinariesIncludesRenamedCore(t *testing.T) {
	for _, name := range []string{
		"nekogo_core", "nekogo_core.exe",
		"nekobox_core", "nekobox_core.exe",
	} {
		if err := validateExtraProcessBinary(name); err != nil {
			t.Errorf("validateExtraProcessBinary(%q) = %v, want allowed", name, err)
		}
	}
	if err := validateExtraProcessBinary("evil.exe"); err == nil {
		t.Error("validateExtraProcessBinary(evil.exe) = nil, want rejection")
	}
}

func TestIsNekoboxCoreConnectionIncludesRenamedCore(t *testing.T) {
	for _, process := range []string{"nekogo_core", "nekogo_core.exe", `C:\app\bin\nekogo_core.exe`} {
		if !isNekoboxCoreConnection(process, "") {
			t.Errorf("isNekoboxCoreConnection(%q, \"\") = false, want true", process)
		}
	}
	for _, outbound := range []string{"nekobox_core", "nekobox_core.exe"} {
		if !isNekoboxCoreConnection("", outbound) {
			t.Errorf("isNekoboxCoreConnection(\"\", %q) = false, want true", outbound)
		}
	}
	if isNekoboxCoreConnection("xray.exe", "") {
		t.Error("isNekoboxCoreConnection(xray.exe) = true, want false")
	}
}
