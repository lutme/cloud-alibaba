// Copyright 2026-present lutme. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package seata

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/gblgo/gbl/boot/sdklog"
)

// The SDK requires Fatal to terminate its process. Exercise that contract
// only in a child, and check the diagnostic went through SDK redaction.
func TestSDKTerminalDiagnostics(t *testing.T) {
	log := clientLogger{sdklog.Logger("seata")}
	if os.Getenv("GBLIT_SEATA_LOG_CHILD") == "fatal" {
		log.Fatalf("password=%s", "fixture-leak")
		return
	}
	func() {
		defer func() {
			if v := recover(); v != "startup 7" {
				t.Errorf("panic=%v", v)
			}
		}()
		log.Panicf("startup %d", 7)
	}()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSDKTerminalDiagnostics$")
	cmd.Env = append(os.Environ(), "GBLIT_SEATA_LOG_CHILD=fatal")
	out, err := cmd.CombinedOutput()
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("REDACTED")) || bytes.Contains(out, []byte("fixture-leak")) {
		t.Fatalf("fatal status or redaction: %v", err)
	}
}
