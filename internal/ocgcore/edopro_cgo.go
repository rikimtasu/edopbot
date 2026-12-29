//go:build cgo

package ocgcore

/*
#cgo CXXFLAGS: -std=c++17 -O3 -DNDEBUG -fno-rtti -Wall -Wextra -I${SRCDIR}/../../third_party/ygopro-core -I${SRCDIR}/../../third_party/ygopro-core/lua/src
#cgo windows LDFLAGS: -L${SRCDIR}/lib -locgcore -Wl,-Bstatic -lsqlite3 -lwinpthread -Wl,-Bdynamic -static-libgcc -static-libstdc++
#cgo linux LDFLAGS: -L${SRCDIR}/lib -locgcore -lsqlite3 -lpthread -lstdc++ -lm
#cgo darwin LDFLAGS: -L${SRCDIR}/lib -locgcore -lsqlite3 -lc++ -lm
#include "shim.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
)

type edoproEnv struct {
	ptr *C.ShimEnv
}

type edoproDuel struct {
	ptr *C.ShimDuel
}

func newEDOProEnv(cardsCDBPath, scriptsDir string) (*edoproEnv, error) {
	cCDB := C.CString(cardsCDBPath)
	defer C.free(unsafe.Pointer(cCDB))
	cScripts := C.CString(scriptsDir)
	defer C.free(unsafe.Pointer(cScripts))
	cBase := C.CString(carddb.BaseScriptsDir(scriptsDir))
	defer C.free(unsafe.Pointer(cBase))

	ptr := C.shim_env_create(cCDB, cScripts, cBase)
	if ptr == nil {
		return nil, errors.New("ocgcore: shim_env_create returned nil")
	}
	if errStr := C.shim_env_last_error(ptr); errStr != nil {
		msg := C.GoString(errStr)
		C.shim_env_destroy(ptr)
		return nil, fmt.Errorf("ocgcore: %s", msg)
	}
	return &edoproEnv{ptr: ptr}, nil
}

func (e *edoproEnv) close() {
	if e != nil && e.ptr != nil {
		C.shim_env_destroy(e.ptr)
		e.ptr = nil
	}
}

func (e *edoproEnv) cardCount() uint32 {
	if e == nil || e.ptr == nil {
		return 0
	}
	return uint32(C.shim_env_card_count(e.ptr))
}

func (e *edoproEnv) newDuel(cfg DuelConfig) (*edoproDuel, error) {
	if e == nil || e.ptr == nil {
		return nil, errors.New("ocgcore: nil Env")
	}

	// Allocate C.ShimDuelConfig and all deck uint32 arrays in one C buffer to satisfy cgocheck.
	totalCards := len(cfg.MainDeck[0]) + len(cfg.MainDeck[1]) + len(cfg.ExtraDeck[0]) + len(cfg.ExtraDeck[1])
	cfgBytes := unsafe.Sizeof(C.ShimDuelConfig{})
	allocSize := cfgBytes + uintptr(totalCards)*unsafe.Sizeof(C.uint32_t(0))
	raw := C.malloc(C.size_t(allocSize))
	if raw == nil {
		return nil, errors.New("ocgcore: malloc failed in NewDuel")
	}
	defer C.free(raw)

	cCfg := (*C.ShimDuelConfig)(raw)
	*cCfg = C.ShimDuelConfig{}
	for i := 0; i < 4; i++ {
		cCfg.seed[i] = C.uint64_t(cfg.Seed[i])
	}
	cCfg.flags = C.uint64_t(cfg.Flags)

	var deckBuf []C.uint32_t
	if totalCards > 0 {
		deckBuf = unsafe.Slice((*C.uint32_t)(unsafe.Add(raw, cfgBytes)), totalCards)
	}
	off := 0
	copyDeck := func(src []uint32) (*C.uint32_t, C.uint32_t) {
		if len(src) == 0 {
			return nil, 0
		}
		start := off
		for _, code := range src {
			deckBuf[off] = C.uint32_t(code)
			off++
		}
		return (*C.uint32_t)(unsafe.Pointer(&deckBuf[start])), C.uint32_t(len(src))
	}

	for p := 0; p < 2; p++ {
		cCfg.lp[p] = C.uint32_t(cfg.LP[p])
		cCfg.start_hand[p] = C.uint32_t(cfg.StartHand[p])
		cCfg.draw_count[p] = C.uint32_t(cfg.DrawCount[p])
		cCfg.main_deck[p], cCfg.main_count[p] = copyDeck(cfg.MainDeck[p])
		cCfg.extra_deck[p], cCfg.extra_count[p] = copyDeck(cfg.ExtraDeck[p])
	}

	ptr := C.shim_duel_create(e.ptr, cCfg)
	if ptr == nil {
		return nil, errors.New("ocgcore: shim_duel_create failed")
	}
	return &edoproDuel{ptr: ptr}, nil
}

func (e *edoproEnv) newDuelFromState(cfg StateConfig) (*edoproDuel, error) {
	if e == nil || e.ptr == nil {
		return nil, errors.New("ocgcore: nil Env")
	}

	// Single C allocation holding C.ShimStateConfig + C.ShimPlacedCard slice to satisfy cgocheck.
	cfgBytes := unsafe.Sizeof(C.ShimStateConfig{})
	cardAlign := unsafe.Alignof(C.ShimPlacedCard{})
	cardsOff := (cfgBytes + cardAlign - 1) &^ (cardAlign - 1)
	allocSize := cardsOff + uintptr(len(cfg.Cards))*unsafe.Sizeof(C.ShimPlacedCard{})
	raw := C.malloc(C.size_t(allocSize))
	if raw == nil {
		return nil, errors.New("ocgcore: malloc failed in NewDuelFromState")
	}
	defer C.free(raw)

	cCfg := (*C.ShimStateConfig)(raw)
	*cCfg = C.ShimStateConfig{}
	for i := 0; i < 4; i++ {
		cCfg.seed[i] = C.uint64_t(cfg.Seed[i])
	}
	cCfg.flags = C.uint64_t(cfg.Flags)
	cCfg.lp[0] = C.uint32_t(cfg.LP[0])
	cCfg.lp[1] = C.uint32_t(cfg.LP[1])
	cCfg.turn_player = C.uint8_t(cfg.TurnPlayer & 0x1)

	if len(cfg.Cards) > 0 {
		cardsPtr := (*C.ShimPlacedCard)(unsafe.Add(raw, cardsOff))
		cCards := unsafe.Slice(cardsPtr, len(cfg.Cards))
		for i, pc := range cfg.Cards {
			cCards[i] = C.ShimPlacedCard{
				code:  C.uint32_t(pc.Code),
				owner: C.uint8_t(pc.Owner & 0x1),
				con:   C.uint8_t(pc.Con & 0x1),
				loc:   C.uint32_t(pc.Loc),
				seq:   C.uint32_t(pc.Seq),
				pos:   C.uint32_t(pc.Pos),
			}
		}
		cCfg.cards = cardsPtr
		cCfg.card_count = C.uint32_t(len(cfg.Cards))
	}

	ptr := C.shim_duel_create_from_state(e.ptr, cCfg)
	if ptr == nil {
		return nil, errors.New("ocgcore: shim_duel_create_from_state failed")
	}
	return &edoproDuel{ptr: ptr}, nil
}

func (d *edoproDuel) close() {
	if d != nil && d.ptr != nil {
		C.shim_duel_destroy(d.ptr)
		d.ptr = nil
	}
}

func copyStepResult(res *C.ShimStepResult) StepResult {
	sr := StepResult{
		Status:         Status(res.status),
		LastMsgType:    uint8(res.last_msg_type),
		AwaitingPlayer: uint8(res.awaiting_player),
		Winner:         uint8(res.winner),
		WinReason:      uint8(res.win_reason),
	}
	if res.msg_data != nil && res.msg_len > 0 {
		sr.Messages = C.GoBytes(unsafe.Pointer(res.msg_data), C.int(res.msg_len))
	}
	return sr
}

func (d *edoproDuel) step() (StepResult, error) {
	if d == nil || d.ptr == nil {
		return StepResult{}, errors.New("ocgcore: nil Duel")
	}
	var cRes C.ShimStepResult
	C.shim_duel_step(d.ptr, &cRes)
	return copyStepResult(&cRes), nil
}

func (d *edoproDuel) respond(resp []byte) error {
	if d == nil || d.ptr == nil {
		return errors.New("ocgcore: nil Duel")
	}
	var ptr *C.uint8_t
	if len(resp) > 0 {
		ptr = (*C.uint8_t)(unsafe.Pointer(&resp[0]))
	}
	if rc := C.shim_duel_respond(d.ptr, ptr, C.uint32_t(len(resp))); rc != 0 {
		return fmt.Errorf("ocgcore: shim_duel_respond failed (%d)", rc)
	}
	return nil
}

func (d *edoproDuel) replay(responses [][]byte) (StepResult, error) {
	if d == nil || d.ptr == nil {
		return StepResult{}, errors.New("ocgcore: nil Duel")
	}
	var cRes C.ShimStepResult
	if len(responses) == 0 {
		C.shim_duel_replay(d.ptr, nil, nil, 0, &cRes)
		return copyStepResult(&cRes), nil
	}

	n := len(responses)
	ptrTableSize := uintptr(n) * unsafe.Sizeof((*C.uint8_t)(nil))
	lenTableSize := uintptr(n) * unsafe.Sizeof(C.uint32_t(0))
	totalBytes := 0
	for _, r := range responses {
		totalBytes += len(r)
	}

	// Single C allocation holding pointer table + length table + payload bytes to satisfy cgocheck.
	allocSize := ptrTableSize + lenTableSize + uintptr(totalBytes)
	raw := C.malloc(C.size_t(allocSize))
	if raw == nil {
		return StepResult{}, errors.New("ocgcore: malloc failed in Replay")
	}
	defer C.free(raw)

	ptrBase := (**C.uint8_t)(raw)
	lenBase := (*C.uint32_t)(unsafe.Add(raw, ptrTableSize))
	ptrTable := unsafe.Slice(ptrBase, n)
	lenTable := unsafe.Slice(lenBase, n)
	dataStart := unsafe.Add(raw, ptrTableSize+lenTableSize)
	var dataBuf []byte
	if totalBytes > 0 {
		dataBuf = unsafe.Slice((*byte)(dataStart), totalBytes)
	}

	off := 0
	for i, r := range responses {
		lenTable[i] = C.uint32_t(len(r))
		if len(r) == 0 {
			ptrTable[i] = nil
			continue
		}
		copy(dataBuf[off:off+len(r)], r)
		ptrTable[i] = (*C.uint8_t)(unsafe.Add(dataStart, off))
		off += len(r)
	}

	C.shim_duel_replay(
		d.ptr,
		ptrBase,
		lenBase,
		C.uint32_t(n),
		&cRes,
	)
	return copyStepResult(&cRes), nil
}

func (d *edoproDuel) queryLocation(con uint8, loc uint32, flags uint32) ([]protocol.QueriedCard, error) {
	if d == nil || d.ptr == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	var outPtr *C.uint8_t
	n := C.shim_duel_query_location(d.ptr, C.uint8_t(con), C.uint32_t(loc), C.uint32_t(flags), &outPtr)
	if outPtr == nil || n == 0 {
		return nil, nil
	}
	raw := C.GoBytes(unsafe.Pointer(outPtr), C.int(n))
	return protocol.ParseLocationQuery(raw)
}

func (d *edoproDuel) queryField() ([]byte, error) {
	if d == nil || d.ptr == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	var outPtr *C.uint8_t
	n := C.shim_duel_query_field(d.ptr, &outPtr)
	if outPtr == nil || n == 0 {
		return nil, nil
	}
	return C.GoBytes(unsafe.Pointer(outPtr), C.int(n)), nil
}
