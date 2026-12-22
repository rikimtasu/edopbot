//go:build !windows

package ocgcore

import (
	"errors"

	"edopbot/internal/protocol"
)

var errYGOProWindowsOnly = errors.New("ocgcore: dynamic Fluorohydride ygopro-core DLL loading is currently supported on Windows only")

type ygoEnv struct{}

type ygoDuel struct{}

// FindYGOProCoreDLL returns an empty string on non-Windows platforms.
func FindYGOProCoreDLL(explicitPath string) string { return "" }

func newYGOProEnv(cardsCDBPath, scriptsDir, dllPath string) (*ygoEnv, error) {
	return nil, errYGOProWindowsOnly
}

func (e *ygoEnv) close() {}

func (e *ygoEnv) cardCount() uint32 { return 0 }

func (e *ygoEnv) newDuel(cfg DuelConfig) (*ygoDuel, error) {
	return nil, errYGOProWindowsOnly
}

func (e *ygoEnv) newDuelFromState(cfg StateConfig) (*ygoDuel, error) {
	return nil, errYGOProWindowsOnly
}

func (d *ygoDuel) close() {}

func (d *ygoDuel) step() (StepResult, error) {
	return StepResult{Status: StatusError, Winner: 0xFF}, errYGOProWindowsOnly
}

func (d *ygoDuel) respond(resp []byte) error {
	return errYGOProWindowsOnly
}

func (d *ygoDuel) respondRaw(resp []byte) error {
	return errYGOProWindowsOnly
}

func (d *ygoDuel) replay(responses [][]byte) (StepResult, error) {
	return StepResult{Status: StatusError, Winner: 0xFF}, errYGOProWindowsOnly
}

func (d *ygoDuel) queryLocation(con uint8, loc uint32, flags uint32) ([]protocol.QueriedCard, error) {
	return nil, errYGOProWindowsOnly
}

func (d *ygoDuel) queryField() ([]byte, error) {
	return nil, errYGOProWindowsOnly
}
