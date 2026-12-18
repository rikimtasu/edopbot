package replay

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

const (
	ReplayIDYRP1 uint32 = 0x31707279 // "yrp1"
	ReplayIDYRP2 uint32 = 0x32707279 // "yrp2"
	ReplayIDYRPX uint32 = 0x58707279 // "yrpX"

	ReplayFlagCompressed     uint32 = 0x1
	ReplayFlagTag            uint32 = 0x2
	ReplayFlagSingleMode     uint32 = 0x8
	ReplayFlagLua64          uint32 = 0x10
	ReplayFlagNewReplay      uint32 = 0x20
	ReplayFlag64BitDuelFlag  uint32 = 0x100
	ReplayFlagExtendedHeader uint32 = 0x200

	baseHeaderSize     = 32
	extendedHeaderSize = 72 // EDOPro ExtendedReplayHeader: 32 + 8 (header_version) + 32 (seed[4])
)

// ErrInputOnlyReplay indicates a classic .yrp/.yrp2 file that stores raw player inputs
// rather than EDOPro .yrpX resolved duel message packets.
var ErrInputOnlyReplay = errors.New("input-only .yrp/.yrp2 replay requires ocgcore re-enactment")

// Header holds the parsed base fields of an EDOPro/YGOPro replay header.
type Header struct {
	ID        uint32
	Version   uint32
	Flag      uint32
	Timestamp uint32
	DataSize  uint32
	Hash      uint32
	Props     [8]byte
	HeaderLen int
}

// Packet represents one resolved ocgcore message packet stored inside an EDOPro .yrpX stream.
type Packet struct {
	Message uint8
	Body    []byte
}

// ParseHeader parses the 32-byte base header (and detects 72-byte extended EDOPro header).
func ParseHeader(raw []byte) (Header, error) {
	if len(raw) < baseHeaderSize {
		return Header{}, fmt.Errorf("replay too short: %d bytes", len(raw))
	}
	var h Header
	h.ID = binary.LittleEndian.Uint32(raw[0:4])
	h.Version = binary.LittleEndian.Uint32(raw[4:8])
	h.Flag = binary.LittleEndian.Uint32(raw[8:12])
	h.Timestamp = binary.LittleEndian.Uint32(raw[12:16])
	h.DataSize = binary.LittleEndian.Uint32(raw[16:20])
	h.Hash = binary.LittleEndian.Uint32(raw[20:24])
	copy(h.Props[:], raw[24:32])

	h.HeaderLen = baseHeaderSize
	if (h.Flag&ReplayFlagExtendedHeader) != 0 && len(raw) >= extendedHeaderSize {
		h.HeaderLen = extendedHeaderSize
	}
	return h, nil
}

// ReadYRPXPackets reads and decodes all ocgcore message packets from an EDOPro .yrpX file.
// Compressed .yrpX payloads (LZMA1) are decompressed via system xz or python3/python stdlib lzma.
func ReadYRPXPackets(raw []byte) ([]Packet, Header, error) {
	h, err := ParseHeader(raw)
	if err != nil {
		return nil, h, err
	}
	if h.ID == ReplayIDYRP1 || h.ID == ReplayIDYRP2 {
		return nil, h, ErrInputOnlyReplay
	}
	if h.ID != ReplayIDYRPX {
		return nil, h, fmt.Errorf("unsupported replay magic 0x%08x", h.ID)
	}
	payload := raw[h.HeaderLen:]
	if (h.Flag & ReplayFlagCompressed) != 0 {
		dec, err := decompressLZMA1(h.Props[:5], uint64(h.DataSize), payload)
		if err != nil {
			return nil, h, fmt.Errorf("decompress .yrpX LZMA1: %w", err)
		}
		payload = dec
	}

	off := skipYRPXPreamble(payload, h.Flag)
	var packets []Packet
	for off+5 <= len(payload) {
		msg := payload[off]
		pktLen := int(binary.LittleEndian.Uint32(payload[off+1 : off+5]))
		off += 5
		if pktLen < 0 || off+pktLen > len(payload) {
			break
		}
		body := make([]byte, pktLen)
		copy(body, payload[off:off+pktLen])
		packets = append(packets, Packet{Message: msg, Body: body})
		off += pktLen
	}
	if len(packets) == 0 {
		return nil, h, fmt.Errorf("no valid packets found in .yrpX stream")
	}
	return packets, h, nil
}

// skipYRPXPreamble advances past EDOPro's ParseNames() + ParseParams() preamble
// at the start of a .yrpX payload. Returns 0 if the buffer looks like a raw packet stream.
func skipYRPXPreamble(payload []byte, flag uint32) int {
	off := 0
	const nameBytes = 40 // 20 UTF-16LE code units

	readU32 := func() (uint32, bool) {
		if off+4 > len(payload) {
			return 0, false
		}
		v := binary.LittleEndian.Uint32(payload[off : off+4])
		off += 4
		return v, true
	}

	if (flag & ReplayFlagSingleMode) != 0 {
		off += 2 * nameBytes
	} else {
		for side := 0; side < 2; side++ {
			var count uint32 = 1
			if (flag & ReplayFlagNewReplay) != 0 {
				var ok bool
				count, ok = readU32()
				if !ok || count == 0 || count > 8 {
					return 0
				}
			} else if (flag & ReplayFlagTag) != 0 {
				count = 2
			}
			off += int(count) * nameBytes
		}
	}

	if (flag & ReplayFlag64BitDuelFlag) != 0 {
		off += 8
	} else {
		off += 4
	}
	if off > len(payload) {
		return 0
	}
	return off
}

func decompressLZMA1(props5 []byte, uncompressedSize uint64, compressed []byte) ([]byte, error) {
	// Build standard 13-byte LZMA_ALONE header: 5-byte props + 8-byte little-endian uncompressed size.
	var hdr [13]byte
	copy(hdr[:5], props5)
	if uncompressedSize == 0 {
		binary.LittleEndian.PutUint64(hdr[5:13], ^uint64(0))
	} else {
		binary.LittleEndian.PutUint64(hdr[5:13], uncompressedSize)
	}
	input := make([]byte, 0, 13+len(compressed))
	input = append(input, hdr[:]...)
	input = append(input, compressed...)

	const maxDecompressedReplayBytes = 64 << 20 // 64 MiB cap against decompression bombs

	// 1. Try system xz binary if available.
	if xzPath, err := exec.LookPath("xz"); err == nil {
		cmd := exec.Command(xzPath, "-dc", "--format=lzma")
		cmd.Stdin = bytes.NewReader(input)
		out := &limitedBuffer{max: maxDecompressedReplayBytes}
		cmd.Stdout = out
		if err := cmd.Run(); err == nil && out.buf.Len() > 0 {
			return out.buf.Bytes(), nil
		}
	}

	// 2. Fall back to python3 / python stdlib lzma (works on Windows/macOS/Linux with zero extra deps).
	const pyScript = "import sys, lzma; sys.stdout.buffer.write(lzma.decompress(sys.stdin.buffer.read(), format=lzma.FORMAT_ALONE))"
	for _, py := range []string{"python3", "python"} {
		if pyPath, err := exec.LookPath(py); err == nil {
			cmd := exec.Command(pyPath, "-c", pyScript)
			cmd.Stdin = bytes.NewReader(input)
			out := &limitedBuffer{max: maxDecompressedReplayBytes}
			cmd.Stdout = out
			if err := cmd.Run(); err == nil && out.buf.Len() > 0 {
				return out.buf.Bytes(), nil
			}
		}
	}
	return nil, errors.New("compressed .yrpX requires 'xz' or 'python3'/'python' on PATH for LZMA1 decompression")
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, fmt.Errorf("decompressed .yrpX exceeded %d bytes", l.max)
	}
	return l.buf.Write(p)
}

// MineSummary reports the results of mining a replay directory.
type MineSummary struct {
	FilesScanned     int
	YRPXMined        int
	SkippedInputOnly int
	SkippedErrors    int
	ChokePoints      int
	Openers          int
}

type chainEvent struct {
	code       uint32
	controller uint8
	negated    bool
}

type duelTrace struct {
	winner       int // 0 or 1; -1 if unknown
	chokeEvents  []chainEvent
	openerEvents [2][]openerEvent
}

type openerEvent struct {
	code      uint32
	firstPlay bool
}

// ExtractDuelTrace parses a sequence of .yrpX packets into winner, chain resolution/negation
// events, and Turn-1/Turn-2 opening action events.
func ExtractDuelTrace(packets []Packet) duelTrace {
	tr := duelTrace{winner: -1}
	turn := 0
	var turnPlayer uint8
	actionsThisTurn := 0
	var activeChain []chainEvent
	seenOpener := [2]map[uint32]bool{
		make(map[uint32]bool),
		make(map[uint32]bool),
	}

	recordOpener := func(p uint8, code uint32) {
		p &= 0x1
		if code == 0 || turn < 1 || turn > 2 || p != turnPlayer {
			return
		}
		if actionsThisTurn >= 4 {
			return
		}
		actionsThisTurn++
		if seenOpener[p][code] {
			return
		}
		seenOpener[p][code] = true
		tr.openerEvents[p] = append(tr.openerEvents[p], openerEvent{
			code:      code,
			firstPlay: actionsThisTurn <= 2,
		})
	}

	flushChain := func() {
		if len(activeChain) > 0 {
			tr.chokeEvents = append(tr.chokeEvents, activeChain...)
			activeChain = activeChain[:0]
		}
	}

	for _, pkt := range packets {
		b := pkt.Body
		switch pkt.Message {
		case protocol.MsgNewTurn:
			flushChain()
			if len(b) >= 1 {
				turn++
				turnPlayer = b[0] & 0x1
				actionsThisTurn = 0
			}
		case protocol.MsgWin:
			flushChain()
			if len(b) >= 1 && (b[0] == 0 || b[0] == 1) {
				tr.winner = int(b[0])
			}
		case protocol.MsgSummoning, protocol.MsgSpSummoning:
			if len(b) >= 5 {
				code := binary.LittleEndian.Uint32(b[0:4])
				con := b[4] & 0x1
				recordOpener(con, code)
			}
		case protocol.MsgChaining:
			if len(b) >= 15 {
				code := binary.LittleEndian.Uint32(b[0:4])
				var con uint8
				if len(b) >= 20 {
					con = b[14] & 0x1 // EDOPro 10-byte loc_info layout
				} else {
					con = b[8] & 0x1 // Classic YGOPro 4-byte loc_info layout
				}
				if code != 0 {
					activeChain = append(activeChain, chainEvent{
						code:       code,
						controller: con,
					})
					if len(activeChain) == 1 {
						recordOpener(con, code)
					}
				}
			}
		case protocol.MsgChainNegated, protocol.MsgChainDisabled:
			if len(b) >= 1 {
				idx := int(b[0]) - 1 // 1-based chain link index
				if idx >= 0 && idx < len(activeChain) {
					activeChain[idx].negated = true
				}
			}
		case protocol.MsgChainEnd:
			flushChain()
		}
	}
	flushChain()
	return tr
}

// Miner accumulates replay statistics across multiple duels and compiles a static ReplayPriors table.
type Miner struct {
	replaysCount int
	choke        map[uint32]*search.ChokePointPrior
	openers      map[uint32]*search.OpenerPrior
}

// NewMiner creates a fresh replay miner, optionally seeded from an existing ReplayPriors snapshot.
func NewMiner(base *search.ReplayPriors) *Miner {
	m := &Miner{
		choke:   make(map[uint32]*search.ChokePointPrior),
		openers: make(map[uint32]*search.OpenerPrior),
	}
	if base != nil {
		m.replaysCount = base.ReplaysCount
		for code, cp := range base.ChokePoints {
			c := cp
			c.Code = code
			m.choke[code] = &c
		}
		for code, op := range base.Openers {
			o := op
			o.Code = code
			m.openers[code] = &o
		}
	}
	return m
}

// AddTrace incorporates one parsed duel trace (requires a decisive winner 0 or 1).
func (m *Miner) AddTrace(tr duelTrace) bool {
	if tr.winner != 0 && tr.winner != 1 {
		return false
	}
	m.replaysCount++

	// Deduplicate per-duel choke-point outcomes so one loop doesn't dominate counts.
	type chokeKey struct {
		code    uint32
		con     uint8
		negated bool
	}
	seenChoke := make(map[chokeKey]bool, len(tr.chokeEvents))
	for _, ev := range tr.chokeEvents {
		if ev.code == 0 {
			continue
		}
		k := chokeKey{code: ev.code, con: ev.controller, negated: ev.negated}
		if seenChoke[k] {
			continue
		}
		seenChoke[k] = true

		cp := m.choke[ev.code]
		if cp == nil {
			cp = &search.ChokePointPrior{Code: ev.code}
			m.choke[ev.code] = cp
		}
		activatorWon := int(ev.controller&0x1) == tr.winner
		if ev.negated {
			cp.NegatedTotal++
			if !activatorWon {
				cp.NegatedWins++
			}
		} else {
			cp.ResolvedTot++
			if activatorWon {
				cp.ResolvedWins++
			}
		}
	}

	for p := 0; p < 2; p++ {
		won := p == tr.winner
		for _, ev := range tr.openerEvents[p] {
			op := m.openers[ev.code]
			if op == nil {
				op = &search.OpenerPrior{Code: ev.code}
				m.openers[ev.code] = op
			}
			op.Turn1Total++
			if won {
				op.Turn1Wins++
			}
			if ev.firstPlay {
				op.FirstPlays++
			}
		}
	}
	return true
}

// Build compiles the accumulated counts into a compact ReplayPriors struct using
// Laplace-smoothed empirical win-rate deltas.
func (m *Miner) Build(minSamples int) *search.ReplayPriors {
	if minSamples < 1 {
		minSamples = 3
	}
	out := &search.ReplayPriors{
		GeneratedAt:  time.Now().UTC().Format("2006-01-02"),
		ReplaysCount: m.replaysCount,
		ChokePoints:  make(map[uint32]search.ChokePointPrior),
		Openers:      make(map[uint32]search.OpenerPrior),
	}

	for code, cp := range m.choke {
		if cp.NegatedTotal+cp.ResolvedTot < minSamples {
			continue
		}
		// Laplace-smoothed win rates (prior k=4 centered at 0.50).
		resolveWR := (float64(cp.ResolvedWins) + 2.0) / (float64(cp.ResolvedTot) + 4.0)
		boost := (resolveWR - 0.5) * 1.4
		if cp.NegatedTotal > 0 {
			negOppWR := (float64(cp.NegatedWins) + 2.0) / (float64(cp.NegatedTotal) + 4.0)
			boost += (negOppWR - 0.5) * 1.6
		}
		boost = math.Round(math.Max(-0.40, math.Min(1.20, boost))*1000) / 1000
		c := *cp
		c.ThreatBoost = boost
		out.ChokePoints[code] = c
	}

	for code, op := range m.openers {
		if op.Turn1Total < minSamples {
			continue
		}
		// Laplace-smoothed Turn-1/2 win rate (prior k=6 centered at 0.50).
		wr := (float64(op.Turn1Wins) + 3.0) / (float64(op.Turn1Total) + 6.0)
		firstRatio := float64(op.FirstPlays) / float64(op.Turn1Total)
		bonus := (wr-0.5)*6.0 + firstRatio*0.5
		bonus = math.Round(math.Max(-1.0, math.Min(2.5, bonus))*1000) / 1000
		o := *op
		o.PriorBonus = bonus
		out.Openers[code] = o
	}

	return out
}

// MineDirectory walks dir recursively, parsing all .yrpX/.yrp/.yrp2 files into ReplayPriors.
func MineDirectory(dir string, base *search.ReplayPriors, minSamples int) (*search.ReplayPriors, MineSummary, error) {
	miner := NewMiner(base)
	var sum MineSummary
	if _, err := os.Stat(dir); err != nil {
		return nil, sum, fmt.Errorf("stat %s: %w", dir, err)
	}

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if filepath.Clean(path) == filepath.Clean(dir) {
				return err
			}
			sum.SkippedErrors++
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".yrpx" && ext != ".yrp" && ext != ".yrp2" {
			return nil
		}
		sum.FilesScanned++
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			sum.SkippedErrors++
			return nil
		}
		pkts, _, perr := ReadYRPXPackets(raw)
		if perr != nil {
			if errors.Is(perr, ErrInputOnlyReplay) {
				sum.SkippedInputOnly++
			} else {
				sum.SkippedErrors++
			}
			return nil
		}
		tr := ExtractDuelTrace(pkts)
		if miner.AddTrace(tr) {
			sum.YRPXMined++
		}
		return nil
	})
	if err != nil {
		return nil, sum, err
	}

	priors := miner.Build(minSamples)
	sum.ChokePoints = len(priors.ChokePoints)
	sum.Openers = len(priors.Openers)
	return priors, sum, nil
}

// SaveReplayPriors writes ReplayPriors atomically as formatted JSON.
func SaveReplayPriors(path string, priors *search.ReplayPriors) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(priors, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, 0o644)
	}
	return nil
}

// TopChokePoints returns up to n highest-impact choke points sorted descending.
func TopChokePoints(p *search.ReplayPriors, n int) []search.ChokePointPrior {
	if p == nil || len(p.ChokePoints) == 0 {
		return nil
	}
	list := make([]search.ChokePointPrior, 0, len(p.ChokePoints))
	for _, cp := range p.ChokePoints {
		list = append(list, cp)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].ThreatBoost != list[j].ThreatBoost {
			return list[i].ThreatBoost > list[j].ThreatBoost
		}
		return list[i].Code < list[j].Code
	})
	if n > 0 && len(list) > n {
		list = list[:n]
	}
	return list
}

// TopOpeners returns up to n highest-priority opening cards sorted descending.
func TopOpeners(p *search.ReplayPriors, n int) []search.OpenerPrior {
	if p == nil || len(p.Openers) == 0 {
		return nil
	}
	list := make([]search.OpenerPrior, 0, len(p.Openers))
	for _, op := range p.Openers {
		list = append(list, op)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].PriorBonus != list[j].PriorBonus {
			return list[i].PriorBonus > list[j].PriorBonus
		}
		return list[i].Code < list[j].Code
	})
	if n > 0 && len(list) > n {
		list = list[:n]
	}
	return list
}
