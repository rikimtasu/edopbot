package ocgcore

import (
	"errors"
	"fmt"
	"strings"

	"edopbot/internal/protocol"
)

//go:generate go run ../../scripts/build_ocgcore.go

// CoreKind selects which YGO simulation core backs an Env.
type CoreKind string

const (
	// CoreEDOPro uses the statically linked Project Ignis / EDOPro ocgcore (CGO).
	CoreEDOPro CoreKind = "edopro"
	// CoreYGOPro uses a dynamically loaded Fluorohydride ygopro-core DLL.
	CoreYGOPro CoreKind = "ygopro"
)

// ParseCoreKind normalizes a CLI/config core selector string.
func ParseCoreKind(raw string) (CoreKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "edopro", "ignis", "ignis-core":
		return CoreEDOPro, nil
	case "ygopro", "fluorohydride", "fluoro", "srvpro", "classic":
		return CoreYGOPro, nil
	default:
		return "", fmt.Errorf("ocgcore: unknown core %q (expected edopro or ygopro)", raw)
	}
}

// EnvOptions configures which simulation core and optional DLL path NewEnvWithOptions uses.
type EnvOptions struct {
	Core        CoreKind
	CoreDLLPath string // Optional explicit path to Fluorohydride ygopro-core DLL (CoreYGOPro only).
}

// Status mirrors ShimStatus from shim.h.
type Status int32

const (
	StatusError    Status = -2
	StatusRetry    Status = -1
	StatusEnd      Status = 0 // matches OCG_DUEL_STATUS_END
	StatusAwaiting Status = 1 // matches OCG_DUEL_STATUS_AWAITING
	StatusContinue Status = 2 // matches OCG_DUEL_STATUS_CONTINUE
)

// Env holds the shared, read-only preloaded cards.cdb and cached Lua scripts.
type Env struct {
	core   CoreKind
	edopro *edoproEnv
	ygo    *ygoEnv
}

func (e *Env) isValid() bool {
	if e == nil {
		return false
	}
	return e.edopro != nil || e.ygo != nil
}

// NewEnv loads cards.cdb and indexes scriptsDir using the default EDOPro core.
func NewEnv(cardsCDBPath, scriptsDir string) (*Env, error) {
	return NewEnvWithOptions(cardsCDBPath, scriptsDir, EnvOptions{Core: CoreEDOPro})
}

// NewEnvWithOptions loads cards.cdb and indexes scriptsDir for the requested simulation core.
func NewEnvWithOptions(cardsCDBPath, scriptsDir string, opts EnvOptions) (*Env, error) {
	core := opts.Core
	if core == "" {
		core = CoreEDOPro
	}
	switch core {
	case CoreEDOPro:
		be, err := newEDOProEnv(cardsCDBPath, scriptsDir)
		if err != nil {
			return nil, err
		}
		return &Env{core: CoreEDOPro, edopro: be}, nil
	case CoreYGOPro:
		be, err := newYGOProEnv(cardsCDBPath, scriptsDir, opts.CoreDLLPath)
		if err != nil {
			return nil, err
		}
		return &Env{core: CoreYGOPro, ygo: be}, nil
	default:
		return nil, fmt.Errorf("ocgcore: unsupported core %q", core)
	}
}

// CoreKind returns which simulation core backs this Env.
func (e *Env) CoreKind() CoreKind {
	if e == nil || e.core == "" {
		return CoreEDOPro
	}
	return e.core
}

// ProtocolDialect returns the wire-message dialect emitted by duels created from this Env.
func (e *Env) ProtocolDialect() protocol.ProtocolDialect {
	if e != nil && e.core == CoreYGOPro {
		return protocol.DialectYGOPro
	}
	return protocol.DialectEDOPro
}

// Close releases the underlying core environment.
func (e *Env) Close() {
	if e == nil {
		return
	}
	if e.edopro != nil {
		e.edopro.close()
		e.edopro = nil
	}
	if e.ygo != nil {
		e.ygo.close()
		e.ygo = nil
	}
}

// CardCount returns the number of preloaded cards in Env.
func (e *Env) CardCount() uint32 {
	if e == nil {
		return 0
	}
	if e.edopro != nil {
		return e.edopro.cardCount()
	}
	if e.ygo != nil {
		return e.ygo.cardCount()
	}
	return 0
}

// DuelConfig configures a single headless duel instance.
type DuelConfig struct {
	Seed      [4]uint64
	Flags     uint64
	LP        [2]uint32
	StartHand [2]uint32
	DrawCount [2]uint32
	MainDeck  [2][]uint32 // index 0 = top of deck
	ExtraDeck [2][]uint32
}

// PlacedCard describes a single card placed into a shadow duel state.
type PlacedCard struct {
	Code  uint32
	Owner uint8
	Con   uint8
	Loc   uint32
	Seq   uint32
	Pos   uint32
}

// StateConfig configures a shadow duel reconstructed directly from a mid-game board state.
type StateConfig struct {
	Seed       [4]uint64
	Flags      uint64
	LP         [2]uint32
	TurnPlayer uint8
	Cards      []PlacedCard
}

// StepResult is the Go-owned copy of a core step result after a Step or Replay call.
type StepResult struct {
	Status         Status
	Messages       []byte
	LastMsgType    uint8
	AwaitingPlayer uint8
	Winner         uint8
	WinReason      uint8
}

// Duel owns a single active duel instance. It must only be used from one OS-locked thread.
type Duel struct {
	core   CoreKind
	edopro *edoproDuel
	ygo    *ygoDuel
}

// CoreKind returns which simulation core backs this Duel.
func (d *Duel) CoreKind() CoreKind {
	if d == nil || d.core == "" {
		return CoreEDOPro
	}
	return d.core
}

// ProtocolDialect returns the wire-message dialect emitted by this Duel.
func (d *Duel) ProtocolDialect() protocol.ProtocolDialect {
	if d != nil && d.core == CoreYGOPro {
		return protocol.DialectYGOPro
	}
	return protocol.DialectEDOPro
}

// NewDuel instantiates and starts a duel on the calling OS thread.
func (e *Env) NewDuel(cfg DuelConfig) (*Duel, error) {
	if !e.isValid() {
		return nil, errors.New("ocgcore: nil Env")
	}
	if e.edopro != nil {
		d, err := e.edopro.newDuel(cfg)
		if err != nil {
			return nil, err
		}
		return &Duel{core: CoreEDOPro, edopro: d}, nil
	}
	d, err := e.ygo.newDuel(cfg)
	if err != nil {
		return nil, err
	}
	return &Duel{core: CoreYGOPro, ygo: d}, nil
}

// NewDuelFromState reconstructs and starts a shadow duel from an explicit board snapshot.
func (e *Env) NewDuelFromState(cfg StateConfig) (*Duel, error) {
	if !e.isValid() {
		return nil, errors.New("ocgcore: nil Env")
	}
	if e.edopro != nil {
		d, err := e.edopro.newDuelFromState(cfg)
		if err != nil {
			return nil, err
		}
		return &Duel{core: CoreEDOPro, edopro: d}, nil
	}
	d, err := e.ygo.newDuelFromState(cfg)
	if err != nil {
		return nil, err
	}
	return &Duel{core: CoreYGOPro, ygo: d}, nil
}

// Close destroys the underlying duel instance.
func (d *Duel) Close() {
	if d == nil {
		return
	}
	if d.edopro != nil {
		d.edopro.close()
		d.edopro = nil
	}
	if d.ygo != nil {
		d.ygo.close()
		d.ygo = nil
	}
}

// Step advances the duel until StatusAwaiting, StatusEnd, StatusRetry, or StatusError.
func (d *Duel) Step() (StepResult, error) {
	if d == nil {
		return StepResult{}, errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.step()
	}
	if d.ygo != nil {
		return d.ygo.step()
	}
	return StepResult{}, errors.New("ocgcore: nil Duel")
}

// Respond sets the binary response for the current awaiting prompt.
// For CoreYGOPro duels, canonical EDOPro responses are automatically translated to
// classic Fluorohydride wire format using the last decoded prompt.
func (d *Duel) Respond(resp []byte) error {
	if d == nil {
		return errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.respond(resp)
	}
	if d.ygo != nil {
		return d.ygo.respond(resp)
	}
	return errors.New("ocgcore: nil Duel")
}

// RespondRaw sets the binary response bytes directly without dialect translation.
func (d *Duel) RespondRaw(resp []byte) error {
	if d == nil {
		return errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.respond(resp)
	}
	if d.ygo != nil {
		return d.ygo.respondRaw(resp)
	}
	return errors.New("ocgcore: nil Duel")
}

// Replay advances a newly created duel deterministically through a sequence of responses.
func (d *Duel) Replay(responses [][]byte) (StepResult, error) {
	if d == nil {
		return StepResult{}, errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.replay(responses)
	}
	if d.ygo != nil {
		return d.ygo.replay(responses)
	}
	return StepResult{}, errors.New("ocgcore: nil Duel")
}

// QueryLocation returns the parsed card list for controller con and location loc.
func (d *Duel) QueryLocation(con uint8, loc uint32, flags uint32) ([]protocol.QueriedCard, error) {
	if d == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.queryLocation(con, loc, flags)
	}
	if d.ygo != nil {
		return d.ygo.queryLocation(con, loc, flags)
	}
	return nil, errors.New("ocgcore: nil Duel")
}

// QueryField returns a canonical OCG_DuelQueryField binary snapshot.
func (d *Duel) QueryField() ([]byte, error) {
	if d == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	if d.edopro != nil {
		return d.edopro.queryField()
	}
	if d.ygo != nil {
		return d.ygo.queryField()
	}
	return nil, errors.New("ocgcore: nil Duel")
}
