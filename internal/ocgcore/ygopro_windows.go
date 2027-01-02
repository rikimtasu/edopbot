//go:build windows

package ocgcore

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"edopbot/internal/protocol"

	_ "modernc.org/sqlite"
)

const (
	ygoSizeSetcode = 16
	ygoSeedCount   = 8

	ygoProcessorWaiting uint32 = 0x10000000
	ygoProcessorEnd     uint32 = 0x20000000

	ygoDefaultDuelOptions uint32 = 5 << 16 // Fluorohydride MASTER_RULE5
	ygoTypeLink           uint32 = 0x4000000

	ygoMaxSteps       = 16384
	ygoMaxMsgBufBytes = 4 * 1024 * 1024
	ygoStepTimeout    = 5 * time.Second
)

// ygoCardData matches Fluorohydride/ygopro-core card_data.h (80 bytes on 64-bit Windows).
type ygoCardData struct {
	Code       uint32
	Alias      uint32
	Setcode    [ygoSizeSetcode]uint16
	Type       uint32
	Level      uint32
	Attribute  uint32
	Race       uint32
	Attack     int32
	Defense    int32
	LScale     uint32
	RScale     uint32
	LinkMarker uint32
	RuleCode   uint32
}

type ygoCoreDLL struct {
	path             string
	dll              *syscall.LazyDLL
	pSetScriptReader *syscall.LazyProc
	pSetCardReader   *syscall.LazyProc
	pSetMsgHandler   *syscall.LazyProc
	pCreateDuelV2    *syscall.LazyProc
	pCreateDuel      *syscall.LazyProc
	pStartDuel       *syscall.LazyProc
	pEndDuel         *syscall.LazyProc
	pSetPlayerInfo   *syscall.LazyProc
	pGetLogMessage   *syscall.LazyProc
	pGetMessage      *syscall.LazyProc
	pProcess         *syscall.LazyProc
	pNewCard         *syscall.LazyProc
	pQueryFieldCard  *syscall.LazyProc
	pQueryFieldInfo  *syscall.LazyProc
	pSetResponseI    *syscall.LazyProc
	pSetResponseB    *syscall.LazyProc
	pPreloadScript   *syscall.LazyProc
	callbacksWired   bool
}

type ygoEnv struct {
	dll         *ygoCoreDLL
	cards       map[uint32]ygoCardData
	scriptPaths map[string]string
	scriptMu    sync.RWMutex
	scriptCache map[string][]byte
	scriptsDir  string
	closed      bool
}

type ygoDuel struct {
	env        *ygoEnv
	handle     uintptr
	lastPrompt protocol.Prompt
}

var (
	ygoKernel32       = syscall.NewLazyDLL("kernel32.dll")
	ygoGetProcessHeap = ygoKernel32.NewProc("GetProcessHeap")
	ygoHeapAlloc      = ygoKernel32.NewProc("HeapAlloc")
	ygoHeapFree       = ygoKernel32.NewProc("HeapFree")

	ygoDLLMu      sync.Mutex
	ygoLoadedDLLs = map[string]*ygoCoreDLL{}
	ygoActiveEnv  *ygoEnv
	ygoCBOnce     sync.Once
	ygoCBCard     uintptr
	ygoCBScript   uintptr
	ygoCBMessage  uintptr
	ygoHeapBufPtr uintptr
	ygoHeapBufCap uintptr
)

// FindYGOProCoreDLL searches for a Fluorohydride ygopro-core DLL without colliding
// with EDOPro's statically linked ocgcore.
func FindYGOProCoreDLL(explicitPath string) string {
	var candidates []string
	if p := strings.TrimSpace(explicitPath); p != "" {
		candidates = append(candidates, p)
	}
	if envPath := strings.TrimSpace(os.Getenv("YGO_OCGCORE_DLL")); envPath != "" {
		candidates = append(candidates, envPath)
	}

	relNames := []string{
		"ocgcore_ygopro64.dll",
		"ocgcore_ygopro.dll",
		"ygopro-core.dll",
		filepath.Join("lib", "ocgcore_ygopro64.dll"),
		filepath.Join("lib", "ocgcore_ygopro.dll"),
		filepath.Join("third_party", "ocgcore_ygopro64.dll"),
		filepath.Join("third_party", "ocgcore_ygopro.dll"),
		filepath.Join("profiles", "ygopro", "ocgcore_ygopro64.dll"),
		filepath.Join("profiles", "ygopro", "ocgcore64.dll"),
		filepath.Join("profiles", "ygopro", "ocgcore.dll"),
	}

	var roots []string
	if exe, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	for _, root := range roots {
		for _, rel := range relNames {
			candidates = append(candidates, filepath.Join(root, rel))
		}
	}

	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			if abs, aerr := filepath.Abs(c); aerr == nil {
				return abs
			}
			return c
		}
	}
	return ""
}

func loadYGOProDLL(dllPath string) (*ygoCoreDLL, error) {
	ygoDLLMu.Lock()
	defer ygoDLLMu.Unlock()

	resolved := FindYGOProCoreDLL(dllPath)
	if resolved == "" {
		if strings.TrimSpace(dllPath) != "" {
			return nil, fmt.Errorf("ocgcore: Fluorohydride ygopro-core DLL not found at %q", dllPath)
		}
		return nil, errors.New("ocgcore: Fluorohydride ygopro-core DLL not found (pass -core-dll or set YGO_OCGCORE_DLL / place ocgcore_ygopro64.dll alongside executable)")
	}
	key := strings.ToLower(resolved)
	if existing, ok := ygoLoadedDLLs[key]; ok {
		return existing, nil
	}

	dll := syscall.NewLazyDLL(resolved)
	if err := dll.Load(); err != nil {
		return nil, fmt.Errorf("ocgcore: failed loading Fluorohydride DLL %q: %w", resolved, err)
	}
	inst := &ygoCoreDLL{
		path:             resolved,
		dll:              dll,
		pSetScriptReader: dll.NewProc("set_script_reader"),
		pSetCardReader:   dll.NewProc("set_card_reader"),
		pSetMsgHandler:   dll.NewProc("set_message_handler"),
		pCreateDuelV2:    dll.NewProc("create_duel_v2"),
		pCreateDuel:      dll.NewProc("create_duel"),
		pStartDuel:       dll.NewProc("start_duel"),
		pEndDuel:         dll.NewProc("end_duel"),
		pSetPlayerInfo:   dll.NewProc("set_player_info"),
		pGetLogMessage:   dll.NewProc("get_log_message"),
		pGetMessage:      dll.NewProc("get_message"),
		pProcess:         dll.NewProc("process"),
		pNewCard:         dll.NewProc("new_card"),
		pQueryFieldCard:  dll.NewProc("query_field_card"),
		pQueryFieldInfo:  dll.NewProc("query_field_info"),
		pSetResponseI:    dll.NewProc("set_responsei"),
		pSetResponseB:    dll.NewProc("set_responseb"),
		pPreloadScript:   dll.NewProc("preload_script"),
	}
	ygoLoadedDLLs[key] = inst
	return inst, nil
}

func ygoNativePtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

func ygoCStringToGo(ptr uintptr) string {
	if ptr == 0 {
		return ""
	}
	var out []byte
	for i := uintptr(0); i < 4096; i++ {
		b := *(*byte)(ygoNativePtr(ptr + i))
		if b == 0 {
			break
		}
		out = append(out, b)
	}
	return string(out)
}

func ygoCopyToScriptHeap(raw []byte) uintptr {
	if len(raw) == 0 {
		return 0
	}
	need := uintptr(len(raw))
	if ygoHeapBufCap < need {
		heap, _, _ := ygoGetProcessHeap.Call()
		if ygoHeapBufPtr != 0 {
			ygoHeapFree.Call(heap, 0, ygoHeapBufPtr)
			ygoHeapBufPtr = 0
			ygoHeapBufCap = 0
		}
		allocSize := need
		if allocSize < 64*1024 {
			allocSize = 64 * 1024
		}
		ptr, _, _ := ygoHeapAlloc.Call(heap, 0, allocSize)
		if ptr == 0 {
			return 0
		}
		ygoHeapBufPtr = ptr
		ygoHeapBufCap = allocSize
	}
	dst := unsafe.Slice((*byte)(ygoNativePtr(ygoHeapBufPtr)), len(raw))
	copy(dst, raw)
	return ygoHeapBufPtr
}

func initYGOProCallbacks() {
	ygoCBOnce.Do(func() {
		ygoCBCard = syscall.NewCallback(func(code uintptr, outPtr uintptr) uintptr {
			if outPtr == 0 {
				return 0
			}
			out := (*ygoCardData)(ygoNativePtr(outPtr))
			env := ygoActiveEnv
			if env == nil {
				*out = ygoCardData{}
				return 0
			}
			if cd, ok := env.cards[uint32(code)]; ok {
				*out = cd
			} else {
				*out = ygoCardData{}
			}
			return 0
		})

		ygoCBScript = syscall.NewCallback(func(namePtr uintptr, lenPtr uintptr) uintptr {
			if lenPtr != 0 {
				*(*int32)(ygoNativePtr(lenPtr)) = 0
			}
			env := ygoActiveEnv
			if env == nil || namePtr == 0 {
				return 0
			}
			name := ygoCStringToGo(namePtr)
			raw := env.readScript(name)
			if len(raw) == 0 {
				return 0
			}
			ptr := ygoCopyToScriptHeap(raw)
			if ptr == 0 {
				return 0
			}
			if lenPtr != 0 {
				*(*int32)(ygoNativePtr(lenPtr)) = int32(len(raw))
			}
			return ptr
		})

		ygoCBMessage = syscall.NewCallback(func(pduel uintptr, msgType uintptr) uintptr {
			return 0
		})
	})
}

func (y *ygoCoreDLL) ensureCallbacksLocked() {
	if y.callbacksWired {
		return
	}
	initYGOProCallbacks()
	y.pSetCardReader.Call(ygoCBCard)
	y.pSetScriptReader.Call(ygoCBScript)
	y.pSetMsgHandler.Call(ygoCBMessage)
	y.callbacksWired = true
}

func unpackYGOSetcode(raw uint64) [ygoSizeSetcode]uint16 {
	var out [ygoSizeSetcode]uint16
	idx := 0
	for shift := uint(0); shift < 64 && idx < ygoSizeSetcode; shift += 16 {
		val := uint16((raw >> shift) & 0xFFFF)
		if val != 0 {
			out[idx] = val
			idx++
		}
	}
	return out
}

func loadYGOCardDB(cardsCDBPath string) (map[uint32]ygoCardData, error) {
	if strings.TrimSpace(cardsCDBPath) == "" {
		return nil, errors.New("ocgcore: empty cards.cdb path")
	}
	var cdbFiles []string
	for _, part := range strings.Split(cardsCDBPath, ";") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("ocgcore: cards.cdb path %q: %w", p, err)
		}
		if st.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil {
				return nil, fmt.Errorf("ocgcore: read cdb dir %q: %w", p, err)
			}
			for _, ent := range entries {
				if !ent.IsDir() && strings.HasSuffix(strings.ToLower(ent.Name()), ".cdb") {
					cdbFiles = append(cdbFiles, filepath.Join(p, ent.Name()))
				}
			}
		} else {
			cdbFiles = append(cdbFiles, p)
		}
	}
	if len(cdbFiles) == 0 {
		return nil, fmt.Errorf("ocgcore: no .cdb files found at %q", cardsCDBPath)
	}

	cards := make(map[uint32]ygoCardData, 16384)
	for _, f := range cdbFiles {
		db, err := sql.Open("sqlite", f)
		if err != nil {
			return nil, fmt.Errorf("ocgcore: open sqlite %q: %w", f, err)
		}
		rows, qerr := db.Query(`SELECT id, alias, setcode, type, level, race, attribute, atk, def FROM datas`)
		if qerr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("ocgcore: query datas in %q: %w", f, qerr)
		}
		for rows.Next() {
			var (
				id, alias, typ, rawLevel, race, attr int64
				setcode                              int64
				atk, def                             int64
			)
			if serr := rows.Scan(&id, &alias, &setcode, &typ, &rawLevel, &race, &attr, &atk, &def); serr != nil {
				continue
			}
			cd := ygoCardData{
				Code:      uint32(id),
				Alias:     uint32(alias),
				Setcode:   unpackYGOSetcode(uint64(setcode)),
				Type:      uint32(typ),
				Level:     uint32(rawLevel) & 0xFF,
				Attribute: uint32(attr),
				Race:      uint32(race),
				Attack:    int32(atk),
				Defense:   int32(def),
				LScale:    (uint32(rawLevel) >> 24) & 0xFF,
				RScale:    (uint32(rawLevel) >> 16) & 0xFF,
			}
			if cd.Type&ygoTypeLink != 0 {
				cd.LinkMarker = uint32(def)
				cd.Defense = 0
			}
			cards[cd.Code] = cd
		}
		_ = rows.Close()
		_ = db.Close()
	}
	return cards, nil
}

func indexYGOScripts(scriptsDir string) (map[string]string, error) {
	idx := make(map[string]string, 16384)
	if strings.TrimSpace(scriptsDir) == "" {
		return idx, nil
	}
	st, err := os.Stat(scriptsDir)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("ocgcore: scripts directory %q not found", scriptsDir)
	}
	err = filepath.WalkDir(scriptsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".lua") {
			return nil
		}
		rel, rerr := filepath.Rel(scriptsDir, path)
		if rerr == nil {
			relKey := strings.ToLower(filepath.ToSlash(rel))
			idx[relKey] = path
		}
		baseKey := strings.ToLower(d.Name())
		if _, exists := idx[baseKey]; !exists {
			idx[baseKey] = path
		}
		return nil
	})
	return idx, err
}

func (e *ygoEnv) readScript(name string) []byte {
	if e == nil || name == "" {
		return nil
	}
	norm := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "./"))
	norm = strings.TrimPrefix(norm, "script/")
	base := strings.ToLower(filepath.Base(norm))

	e.scriptMu.RLock()
	if raw, ok := e.scriptCache[norm]; ok {
		e.scriptMu.RUnlock()
		return raw
	}
	if raw, ok := e.scriptCache[base]; ok {
		e.scriptMu.RUnlock()
		return raw
	}
	e.scriptMu.RUnlock()

	fullPath := e.scriptPaths[norm]
	if fullPath == "" {
		fullPath = e.scriptPaths[base]
	}
	if fullPath == "" {
		return nil
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	if len(raw) == 0 {
		return nil
	}

	e.scriptMu.Lock()
	e.scriptCache[norm] = raw
	e.scriptCache[base] = raw
	e.scriptMu.Unlock()
	return raw
}

func newYGOProEnv(cardsCDBPath, scriptsDir, dllPath string) (*ygoEnv, error) {
	dll, err := loadYGOProDLL(dllPath)
	if err != nil {
		return nil, err
	}
	cards, err := loadYGOCardDB(cardsCDBPath)
	if err != nil {
		return nil, err
	}
	scripts, err := indexYGOScripts(scriptsDir)
	if err != nil {
		return nil, err
	}
	return &ygoEnv{
		dll:         dll,
		cards:       cards,
		scriptPaths: scripts,
		scriptCache: make(map[string][]byte, 256),
		scriptsDir:  scriptsDir,
	}, nil
}

func (e *ygoEnv) close() {
	if e == nil {
		return
	}
	ygoDLLMu.Lock()
	if ygoActiveEnv == e {
		ygoActiveEnv = nil
	}
	e.closed = true
	ygoDLLMu.Unlock()
}

func (e *ygoEnv) cardCount() uint32 {
	if e == nil {
		return 0
	}
	return uint32(len(e.cards))
}

func expandSeedsToYGOPro(seed [4]uint64) [ygoSeedCount]uint32 {
	var s [4]uint64 = seed
	if s[0] == 0 && s[1] == 0 && s[2] == 0 && s[3] == 0 {
		x := uint64(0x9E3779B97F4A7C15)
		for i := 0; i < 4; i++ {
			x += 0x9E3779B97F4A7C15
			z := x
			z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
			z = (z ^ (z >> 27)) * 0x94D049BB133111EB
			s[i] = z ^ (z >> 31)
			if s[i] == 0 {
				s[i] = uint64(i + 1)
			}
		}
	}
	var out [ygoSeedCount]uint32
	for i := 0; i < 4; i++ {
		out[i*2] = uint32(s[i])
		out[i*2+1] = uint32(s[i] >> 32)
		if out[i*2] == 0 {
			out[i*2] = uint32(i*2 + 1337)
		}
		if out[i*2+1] == 0 {
			out[i*2+1] = uint32(i*2 + 1338)
		}
	}
	return out
}

// translateFlagsToYGOPro maps EDOPro DUEL_MODE_* / DUEL_* flags onto Fluorohydride start_duel options.
func translateFlagsToYGOPro(flags uint64) uint32 {
	if flags == 0 {
		return ygoDefaultDuelOptions
	}
	// Preserve classic low-byte option flags (DUEL_TEST_MODE, DUEL_ATTACK_FIRST_TURN,
	// DUEL_PSEUDO_SHUFFLE, DUEL_TAG_MODE, DUEL_SIMPLE_AI).
	low := uint32(flags) & 0x7F
	// If caller passed a classic Fluorohydride rule mask (bits 16..18 = 1..5) without EDOPro MR5 bits.
	const edoproMR5Mask uint64 = 0x2e800
	if flags == edoproMR5Mask || (flags&0x20000) != 0 && (flags&0x8000) != 0 {
		return ygoDefaultDuelOptions | low
	}
	rule := uint32((flags >> 16) & 0x7)
	if rule >= 1 && rule <= 5 {
		return (rule << 16) | low
	}
	return ygoDefaultDuelOptions | low
}

func (e *ygoEnv) createHandleLocked(seed [4]uint64) (uintptr, error) {
	if e == nil || e.closed || e.dll == nil {
		return 0, errors.New("ocgcore: closed or nil Fluorohydride Env")
	}
	e.dll.ensureCallbacksLocked()
	ygoActiveEnv = e

	seeds := expandSeedsToYGOPro(seed)
	var handle uintptr
	if err := e.dll.pCreateDuelV2.Find(); err == nil {
		handle, _, _ = e.dll.pCreateDuelV2.Call(uintptr(unsafe.Pointer(&seeds[0])))
	} else {
		handle, _, _ = e.dll.pCreateDuel.Call(uintptr(seeds[0]))
	}
	if handle == 0 {
		return 0, errors.New("ocgcore: Fluorohydride create_duel failed")
	}

	// Note: Fluorohydride's create_duel / create_duel_v2 already loads constant.lua,
	// utility.lua, and procedure.lua in order inside script_system::load_script.
	// Re-preloading utility.lua here resets `Auxiliary = {}` and wipes out every
	// summoning procedure from procedure.lua (AddLinkProcedure, AddSynchroProcedure,
	// AddXyzProcedure, AddFusionProc*, etc.)!
	return handle, nil
}

func (e *ygoEnv) newDuel(cfg DuelConfig) (*ygoDuel, error) {
	ygoDLLMu.Lock()
	defer ygoDLLMu.Unlock()

	handle, err := e.createHandleLocked(cfg.Seed)
	if err != nil {
		return nil, err
	}

	for p := uint32(0); p < 2; p++ {
		lp := cfg.LP[p]
		if lp == 0 {
			lp = 8000
		}
		sh := cfg.StartHand[p]
		if sh == 0 {
			sh = 5
		}
		dc := cfg.DrawCount[p]
		if dc == 0 {
			dc = 1
		}
		e.dll.pSetPlayerInfo.Call(handle, uintptr(p), uintptr(lp), uintptr(sh), uintptr(dc))
	}

	for p := uint32(0); p < 2; p++ {
		for i := len(cfg.MainDeck[p]) - 1; i >= 0; i-- {
			code := cfg.MainDeck[p][i]
			if code == 0 {
				continue
			}
			e.dll.pNewCard.Call(handle, uintptr(code), uintptr(p), uintptr(p), uintptr(protocol.LocationDeck), 0, uintptr(protocol.PosFaceDownDefense))
		}
		for i := len(cfg.ExtraDeck[p]) - 1; i >= 0; i-- {
			code := cfg.ExtraDeck[p][i]
			if code == 0 {
				continue
			}
			e.dll.pNewCard.Call(handle, uintptr(code), uintptr(p), uintptr(p), uintptr(protocol.LocationExtra), 0, uintptr(protocol.PosFaceDownDefense))
		}
	}

	opts := translateFlagsToYGOPro(cfg.Flags)
	e.dll.pStartDuel.Call(handle, uintptr(opts))
	return &ygoDuel{env: e, handle: handle}, nil
}

func (e *ygoEnv) newDuelFromState(cfg StateConfig) (*ygoDuel, error) {
	ygoDLLMu.Lock()
	defer ygoDLLMu.Unlock()

	handle, err := e.createHandleLocked(cfg.Seed)
	if err != nil {
		return nil, err
	}

	for p := uint32(0); p < 2; p++ {
		lp := cfg.LP[p]
		if lp == 0 {
			lp = 8000
		}
		// startingDrawCount = 0 so start_duel does not alter reconstructed hands.
		e.dll.pSetPlayerInfo.Call(handle, uintptr(p), uintptr(lp), 0, 1)
	}

	// 1. Insert Deck & Extra in reverse order so index 0 is top of deck.
	for i := len(cfg.Cards) - 1; i >= 0; i-- {
		pc := cfg.Cards[i]
		if pc.Code == 0 {
			continue
		}
		if _, ok := e.cards[pc.Code]; !ok {
			continue
		}
		if pc.Loc != protocol.LocationDeck && pc.Loc != protocol.LocationExtra {
			continue
		}
		pos := pc.Pos
		if pos == 0 {
			pos = protocol.PosFaceDownDefense
		}
		e.dll.pNewCard.Call(handle, uintptr(pc.Code), uintptr(pc.Owner&0x1), uintptr(pc.Con&0x1), uintptr(pc.Loc), 0, uintptr(pos))
	}

	// 2. Insert MZone, SZone, Hand, Grave, Removed in forward order.
	for _, pc := range cfg.Cards {
		if pc.Code == 0 {
			continue
		}
		if _, ok := e.cards[pc.Code]; !ok {
			continue
		}
		if pc.Loc == protocol.LocationDeck || pc.Loc == protocol.LocationExtra {
			continue
		}
		if pc.Loc == protocol.LocationMZone && pc.Seq >= 7 {
			continue
		}
		if pc.Loc == protocol.LocationSZone && pc.Seq >= 8 {
			continue
		}
		pos := pc.Pos
		if pos == 0 {
			switch pc.Loc {
			case protocol.LocationMZone:
				pos = protocol.PosFaceUpAttack
			case protocol.LocationHand:
				pos = protocol.PosFaceDown
			default:
				pos = protocol.PosFaceUp
			}
		}
		e.dll.pNewCard.Call(handle, uintptr(pc.Code), uintptr(pc.Owner&0x1), uintptr(pc.Con&0x1), uintptr(pc.Loc), uintptr(pc.Seq), uintptr(pos))
	}

	opts := translateFlagsToYGOPro(cfg.Flags)
	e.dll.pStartDuel.Call(handle, uintptr(opts))
	return &ygoDuel{env: e, handle: handle}, nil
}

func (d *ygoDuel) close() {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return
	}
	ygoDLLMu.Lock()
	ygoActiveEnv = d.env
	d.env.dll.pEndDuel.Call(d.handle)
	d.handle = 0
	d.lastPrompt = nil
	ygoDLLMu.Unlock()
}

func translateYGOProProcessStatus(raw uint32, lastMsg uint8) Status {
	if raw&ygoProcessorEnd != 0 {
		return StatusEnd
	}
	if raw&ygoProcessorWaiting != 0 {
		// Fluorohydride can stop at a reveal with just MSG_HINT (e.g.
		// HINT_CODE) left in the buffer. Preserve the notification and
		// advance to a real prompt instead of reporting a missing decision.
		switch lastMsg {
		case protocol.MsgHint, protocol.MsgConfirmCards, protocol.MsgConfirmDeckTop, protocol.MsgConfirmExtraTop:
			return StatusContinue
		}
		return StatusAwaiting
	}
	return StatusContinue
}

func appendFramedYGOMsg(dst []byte, raw []byte) []byte {
	var lenHdr [4]byte
	binary.LittleEndian.PutUint32(lenHdr[:], uint32(len(raw)))
	dst = append(dst, lenHdr[:]...)
	dst = append(dst, raw...)
	return dst
}

func (d *ygoDuel) step() (StepResult, error) {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return StepResult{Status: StatusError, Winner: 0xFF}, errors.New("ocgcore: nil Duel")
	}

	ygoDLLMu.Lock()
	defer ygoDLLMu.Unlock()
	ygoActiveEnv = d.env

	out := StepResult{
		Status: StatusError,
		Winner: 0xFF,
	}
	msgBuf := make([]byte, 0, 4096)
	var rawMsg [0x10000]byte
	sawRetry := false
	status := StatusContinue
	deadline := time.Now().Add(ygoStepTimeout)

	steps := 0
	for steps < ygoMaxSteps {
		steps++
		if (steps&63) == 0 && time.Now().After(deadline) {
			out.Status = StatusError
			break
		}
		procRet, _, _ := d.env.dll.pProcess.Call(d.handle)

		msgLenRet, _, _ := d.env.dll.pGetMessage.Call(d.handle, uintptr(unsafe.Pointer(&rawMsg[0])))
		n := int(int32(msgLenRet))
		if n > 0 && n <= len(rawMsg) {
			if len(msgBuf)+4+n > ygoMaxMsgBufBytes {
				out.Status = StatusError
				break
			}
			chunk := rawMsg[:n]
			msgBuf = appendFramedYGOMsg(msgBuf, chunk)

			msgType := chunk[0]
			out.LastMsgType = msgType
			switch {
			case msgType == protocol.MsgRetry:
				sawRetry = true
			case msgType == protocol.MsgWin && n >= 3:
				out.Winner = chunk[1]
				out.WinReason = chunk[2]
			case protocol.IsPromptMsgType(msgType) && n >= 2:
				out.AwaitingPlayer = chunk[1]
				if pr, perr := protocol.DecodePromptWithDialect(protocol.RawMsg{
					Type: msgType,
					Body: append([]byte(nil), chunk[1:]...),
				}, protocol.DialectYGOPro); perr == nil {
					d.lastPrompt = pr
				}
			}
		}

		status = translateYGOProProcessStatus(uint32(procRet), out.LastMsgType)
		if sawRetry {
			out.Status = StatusRetry
			break
		}
		if status != StatusContinue {
			out.Status = status
			break
		}
	}

	if steps >= ygoMaxSteps && status == StatusContinue && !sawRetry {
		out.Status = StatusError
	}
	if len(msgBuf) > 0 {
		out.Messages = msgBuf
	}
	return out, nil
}

func (d *ygoDuel) respond(resp []byte) error {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return errors.New("ocgcore: nil Duel")
	}
	wire := resp
	if d.lastPrompt != nil {
		wire = protocol.TranslateResponseForDialect(d.lastPrompt, resp, protocol.DialectYGOPro)
	}
	return d.respondRaw(wire)
}

func (d *ygoDuel) respondRaw(resp []byte) error {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return errors.New("ocgcore: nil Duel")
	}
	ygoDLLMu.Lock()
	defer ygoDLLMu.Unlock()
	ygoActiveEnv = d.env

	// Fluorohydride duel::set_responseb copies SIZE_RETURN_VALUE (256) bytes.
	var buf [256]byte
	copy(buf[:], resp)
	d.env.dll.pSetResponseB.Call(d.handle, uintptr(unsafe.Pointer(&buf[0])))
	return nil
}

func (d *ygoDuel) replay(responses [][]byte) (StepResult, error) {
	res, err := d.step()
	if err != nil {
		return res, err
	}
	for _, r := range responses {
		if res.Status != StatusAwaiting {
			return res, nil
		}
		if err := d.respond(r); err != nil {
			res.Status = StatusError
			return res, err
		}
		res, err = d.step()
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

func (d *ygoDuel) queryLocation(con uint8, loc uint32, flags uint32) ([]protocol.QueriedCard, error) {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	// Mask out EDOPro-only query bits not implemented by Fluorohydride ygopro-core;
	// otherwise card::get_infos echoes them in query_flag without writing payload bytes.
	flags &^= protocol.QueryIsPublic | protocol.QueryIsHidden | protocol.QueryCover
	ygoDLLMu.Lock()
	ygoActiveEnv = d.env
	var buf [0x10000]byte
	r, _, _ := d.env.dll.pQueryFieldCard.Call(
		d.handle,
		uintptr(con),
		uintptr(loc),
		uintptr(flags),
		uintptr(unsafe.Pointer(&buf[0])),
		0,
	)
	ygoDLLMu.Unlock()

	n := int(int32(r))
	if n <= 0 || n > len(buf) {
		return nil, nil
	}
	return protocol.ParseLocationQueryClassic(buf[:n])
}

// convertClassicFieldInfoToCanonical translates Fluorohydride query_field_info's
// MSG_RELOAD_FIELD byte layout into EDOPro's OCG_DuelQueryField layout expected by
// BoardState.SyncFromDuel.
func convertClassicFieldInfoToCanonical(classic []byte) []byte {
	if len(classic) < 2 {
		return nil
	}
	off := 0
	// query_field_info starts with MSG_RELOAD_FIELD (162) followed by u8 duel_rule.
	if classic[0] == protocol.MsgReloadField {
		off = 1
	}
	if off >= len(classic) {
		return nil
	}
	duelRule := uint32(classic[off])
	off++

	out := make([]byte, 0, 128)
	out = binary.LittleEndian.AppendUint32(out, duelRule<<16)

	for p := 0; p < 2; p++ {
		if off+4 > len(classic) {
			return nil
		}
		lp := binary.LittleEndian.Uint32(classic[off : off+4])
		off += 4
		out = binary.LittleEndian.AppendUint32(out, lp)

		// 7 MZone slots: classic has u8 occ; if occ!=0 -> u8 pos, u8 overlay_cnt.
		for i := 0; i < 7; i++ {
			if off >= len(classic) {
				return nil
			}
			occ := classic[off]
			off++
			out = append(out, occ)
			if occ != 0 {
				if off+2 > len(classic) {
					return nil
				}
				pos := classic[off]
				ov := uint32(classic[off+1])
				off += 2
				out = append(out, pos)
				out = binary.LittleEndian.AppendUint32(out, ov)
			}
		}

		// 8 SZone slots: classic has u8 occ; if occ!=0 -> u8 pos (no overlay count).
		for i := 0; i < 8; i++ {
			if off >= len(classic) {
				return nil
			}
			occ := classic[off]
			off++
			out = append(out, occ)
			if occ != 0 {
				if off >= len(classic) {
					return nil
				}
				pos := classic[off]
				off++
				out = append(out, pos)
				out = binary.LittleEndian.AppendUint32(out, 0)
			}
		}

		// 6 counts: deck, hand, grave, removed, extra, extra_p (each u8 in classic -> u32 canonical).
		if off+6 > len(classic) {
			return nil
		}
		for i := 0; i < 6; i++ {
			out = binary.LittleEndian.AppendUint32(out, uint32(classic[off+i]))
		}
		off += 6
	}
	return out
}

func (d *ygoDuel) queryField() ([]byte, error) {
	if d == nil || d.handle == 0 || d.env == nil || d.env.dll == nil {
		return nil, errors.New("ocgcore: nil Duel")
	}
	if err := d.env.dll.pQueryFieldInfo.Find(); err != nil {
		return nil, nil
	}
	ygoDLLMu.Lock()
	ygoActiveEnv = d.env
	var buf [0x4000]byte
	r, _, _ := d.env.dll.pQueryFieldInfo.Call(d.handle, uintptr(unsafe.Pointer(&buf[0])))
	ygoDLLMu.Unlock()

	n := int(int32(r))
	if n <= 0 || n > len(buf) {
		return nil, nil
	}
	return convertClassicFieldInfoToCanonical(buf[:n]), nil
}
