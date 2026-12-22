//go:build !cgo

package ocgcore

import (
	"errors"

	"edopbot/internal/protocol"
)

var errEDOProRequiresCGO = errors.New("ocgcore: EDOPro static core requires CGO (build with CGO_ENABLED=1) or select CoreYGOPro (-core ygopro)")

type edoproEnv struct{}

type edoproDuel struct{}

func newEDOProEnv(cardsCDBPath, scriptsDir string) (*edoproEnv, error) {
	return nil, errEDOProRequiresCGO
}

func (e *edoproEnv) close() {}

func (e *edoproEnv) cardCount() uint32 { return 0 }

func (e *edoproEnv) newDuel(cfg DuelConfig) (*edoproDuel, error) {
	return nil, errEDOProRequiresCGO
}

func (e *edoproEnv) newDuelFromState(cfg StateConfig) (*edoproDuel, error) {
	return nil, errEDOProRequiresCGO
}

func (d *edoproDuel) close() {}

func (d *edoproDuel) step() (StepResult, error) {
	return StepResult{Status: StatusError, Winner: 0xFF}, errEDOProRequiresCGO
}

func (d *edoproDuel) respond(resp []byte) error {
	return errEDOProRequiresCGO
}

func (d *edoproDuel) replay(responses [][]byte) (StepResult, error) {
	return StepResult{Status: StatusError, Winner: 0xFF}, errEDOProRequiresCGO
}

func (d *edoproDuel) queryLocation(con uint8, loc uint32, flags uint32) ([]protocol.QueriedCard, error) {
	return nil, errEDOProRequiresCGO
}

func (d *edoproDuel) queryField() ([]byte, error) {
	return nil, errEDOProRequiresCGO
}
