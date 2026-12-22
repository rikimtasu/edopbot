package main

import (
	"os"
	"path/filepath"
	"testing"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
)

func TestResolveCoreOptions(t *testing.T) {
	// Default auto + edopro protocol -> CoreEDOPro.
	opts, err := resolveCoreOptions("auto", "", protocol.DialectEDOPro)
	if err != nil || opts.Core != ocgcore.CoreEDOPro {
		t.Fatalf("auto+edopro = (%+v, %v), want CoreEDOPro", opts, err)
	}

	// Explicit -core ygopro -> CoreYGOPro.
	opts, err = resolveCoreOptions("ygopro", "C:\\foo\\ocgcore_ygopro64.dll", protocol.DialectEDOPro)
	if err != nil || opts.Core != ocgcore.CoreYGOPro || opts.CoreDLLPath != "C:\\foo\\ocgcore_ygopro64.dll" {
		t.Fatalf("explicit ygopro = (%+v, %v)", opts, err)
	}

	// Auto + explicit -core-dll -> CoreYGOPro.
	opts, err = resolveCoreOptions("auto", "C:\\foo\\ocgcore_ygopro64.dll", protocol.DialectEDOPro)
	if err != nil || opts.Core != ocgcore.CoreYGOPro {
		t.Fatalf("auto+dll = (%+v, %v), want CoreYGOPro", opts, err)
	}

	// Auto + ygopro protocol + YGO_OCGCORE_DLL env -> CoreYGOPro.
	tmp := t.TempDir()
	fakeDLL := filepath.Join(tmp, "ocgcore_ygopro64.dll")
	if err := os.WriteFile(fakeDLL, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write fake dll: %v", err)
	}
	t.Setenv("YGO_OCGCORE_DLL", fakeDLL)
	opts, err = resolveCoreOptions("auto", "", protocol.DialectYGOPro)
	if err != nil || opts.Core != ocgcore.CoreYGOPro || opts.CoreDLLPath != fakeDLL {
		t.Fatalf("auto+ygopro+env = (%+v, %v), want CoreYGOPro with %q", opts, err, fakeDLL)
	}

	// Invalid core name -> error.
	if _, err := resolveCoreOptions("bogus", "", protocol.DialectEDOPro); err == nil {
		t.Fatalf("expected error for invalid -core value")
	}
}
