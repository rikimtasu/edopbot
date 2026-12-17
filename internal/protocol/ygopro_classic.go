package protocol

import (
	"encoding/binary"
	"fmt"
)

// DecodePromptWithDialect decodes a game prompt into the shared prompt model.
func DecodePromptWithDialect(msg RawMsg, dialect ProtocolDialect) (Prompt, error) {
	if dialect.normalized() == DialectEDOPro {
		return ParsePrompt(msg)
	}
	return parseClassicPrompt(msg)
}

type classicReader struct {
	b   []byte
	off int
}

func (r *classicReader) rem() int { return len(r.b) - r.off }

func (r *classicReader) take(n int) ([]byte, error) {
	if n < 0 || n > r.rem() {
		return nil, fmt.Errorf("protocol: classic prompt truncated at %d: need %d bytes, have %d", r.off, n, r.rem())
	}
	b := r.b[r.off : r.off+n]
	r.off += n
	return b, nil
}

func (r *classicReader) u8() (uint8, error) {
	b, err := r.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (r *classicReader) u16() (uint16, error) {
	b, err := r.take(2)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint16(b), nil
}

func (r *classicReader) u32() (uint32, error) {
	b, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (r *classicReader) u64() (uint64, error) {
	b, err := r.take(8)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b), nil
}

func (r *classicReader) locInfo(withPosition bool) (LocInfo, error) {
	con, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	loc, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	seq, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	out := LocInfo{Controller: con, Location: loc, Sequence: uint32(seq)}
	if withPosition {
		pos, err := r.u8()
		if err != nil {
			return LocInfo{}, err
		}
		out.Position = uint32(pos)
	}
	return out, nil
}

func (r *classicReader) count(minEntrySize int) (int, error) {
	c, err := r.u8()
	if err != nil {
		return 0, err
	}
	if minEntrySize > 0 && int(c) > r.rem()/minEntrySize {
		return 0, fmt.Errorf("protocol: classic count %d exceeds remaining payload %d", c, r.rem())
	}
	return int(c), nil
}

func (r *classicReader) idleCards() ([]IdleCard, error) {
	cnt, err := r.count(7)
	if err != nil {
		return nil, err
	}
	out := make([]IdleCard, cnt)
	for i := range out {
		code, err := r.u32()
		if err != nil {
			return nil, err
		}
		loc, err := r.locInfo(false)
		if err != nil {
			return nil, err
		}
		out[i] = IdleCard{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: loc.Sequence}
	}
	return out, nil
}

func parseClassicPrompt(msg RawMsg) (Prompt, error) {
	r := classicReader{b: msg.Body}
	short := func(err error) (Prompt, error) { return nil, err }
	switch msg.Type {
	case MsgSelectIdleCmd:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		p := &SelectIdleCmdPrompt{PlayerID: pid}
		if p.Summonable, err = r.idleCards(); err != nil {
			return short(err)
		}
		if p.SpSummonable, err = r.idleCards(); err != nil {
			return short(err)
		}
		if p.Reposable, err = r.idleCards(); err != nil {
			return short(err)
		}
		if p.MSetable, err = r.idleCards(); err != nil {
			return short(err)
		}
		if p.SSetable, err = r.idleCards(); err != nil {
			return short(err)
		}
		// Classic idle activatable entries are code + short location + u32 description.
		cnt, err := r.count(11)
		if err != nil {
			return short(err)
		}
		p.Activatables = make([]ActivatableCard, cnt)
		for i := range p.Activatables {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(false)
			if err != nil {
				return short(err)
			}
			desc, err := r.u32()
			if err != nil {
				return short(err)
			}
			p.Activatables[i] = ActivatableCard{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: loc.Sequence, Desc: uint64(desc)}
		}
		p.CanBP, err = readClassicBool(&r)
		if err != nil {
			return short(err)
		}
		p.CanEP, err = readClassicBool(&r)
		if err != nil {
			return short(err)
		}
		p.CanShuffle, err = readClassicBool(&r)
		if err != nil {
			return short(err)
		}
		return p, nil

	case MsgSelectBattleCmd:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		p := &SelectBattleCmdPrompt{PlayerID: pid}
		cnt, err := r.count(11)
		if err != nil {
			return short(err)
		}
		p.Activatables = make([]ActivatableCard, cnt)
		for i := range p.Activatables {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(false)
			if err != nil {
				return short(err)
			}
			desc, err := r.u32()
			if err != nil {
				return short(err)
			}
			p.Activatables[i] = ActivatableCard{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: loc.Sequence, Desc: uint64(desc)}
		}
		cnt, err = r.count(8)
		if err != nil {
			return short(err)
		}
		p.Attackables = make([]AttackableCard, cnt)
		for i := range p.Attackables {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(true)
			if err != nil {
				return short(err)
			}
			p.Attackables[i] = AttackableCard{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: uint8(loc.Sequence), DirectAttackable: loc.Position != 0}
		}
		p.CanM2, err = readClassicBool(&r)
		if err != nil {
			return short(err)
		}
		p.CanEP, err = readClassicBool(&r)
		if err != nil {
			return short(err)
		}
		return p, nil

	case MsgSelectCard, MsgSelectUnselectCard:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		if msg.Type == MsgSelectCard {
			cancel, err := r.u8()
			if err != nil {
				return short(err)
			}
			min, err := r.u8()
			if err != nil {
				return short(err)
			}
			max, err := r.u8()
			if err != nil {
				return short(err)
			}
			cnt, err := r.count(8)
			if err != nil {
				return short(err)
			}
			cards, err := readClassicSelectCards(&r, cnt)
			if err != nil {
				return short(err)
			}
			return &SelectCardPrompt{PlayerID: pid, Cancelable: cancel != 0, Min: uint32(min), Max: uint32(max), Cards: cards}, nil
		}
		finish, err := r.u8()
		if err != nil {
			return short(err)
		}
		cancel, err := r.u8()
		if err != nil {
			return short(err)
		}
		min, err := r.u8()
		if err != nil {
			return short(err)
		}
		max, err := r.u8()
		if err != nil {
			return short(err)
		}
		selCount, err := r.count(8)
		if err != nil {
			return short(err)
		}
		selected, err := readClassicSelectCards(&r, selCount)
		if err != nil {
			return short(err)
		}
		unselCount, err := r.count(8)
		if err != nil {
			return short(err)
		}
		unselected, err := readClassicSelectCards(&r, unselCount)
		if err != nil {
			return short(err)
		}
		return &SelectUnselectCardPrompt{PlayerID: pid, Finishable: finish != 0, Cancelable: cancel != 0, Min: uint32(min), Max: uint32(max), SelectCards: selected, UnselectCards: unselected}, nil

	case MsgSelectTribute:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cancel, err := r.u8()
		if err != nil {
			return short(err)
		}
		min, err := r.u8()
		if err != nil {
			return short(err)
		}
		max, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(8)
		if err != nil {
			return short(err)
		}
		cards := make([]TributeCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(false)
			if err != nil {
				return short(err)
			}
			release, err := r.u8()
			if err != nil {
				return short(err)
			}
			cards[i] = TributeCardItem{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: loc.Sequence, ReleaseParam: release}
		}
		return &SelectTributePrompt{PlayerID: pid, Cancelable: cancel != 0, Min: uint32(min), Max: uint32(max), Cards: cards}, nil

	case MsgSelectChain:
		return parseClassicSelectChain(msg.Body)

	case MsgSelectSum:
		mode, err := r.u8()
		if err != nil {
			return short(err)
		}
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		acc, err := r.u32()
		if err != nil {
			return short(err)
		}
		min, err := r.u8()
		if err != nil {
			return short(err)
		}
		max, err := r.u8()
		if err != nil {
			return short(err)
		}
		must, err := readClassicSumCards(&r)
		if err != nil {
			return short(err)
		}
		selected, err := readClassicSumCards(&r)
		if err != nil {
			return short(err)
		}
		return &SelectSumPrompt{PlayerID: pid, SelectMode: mode, TargetSum: acc, Min: uint32(min), Max: uint32(max), MustCards: must, SelectCards: selected}, nil

	case MsgSelectEffectYN:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		code, err := r.u32()
		if err != nil {
			return short(err)
		}
		loc, err := r.locInfo(true)
		if err != nil {
			return short(err)
		}
		desc, err := r.u32()
		if err != nil {
			return short(err)
		}
		return &SelectEffectYNPrompt{PlayerID: pid, Code: code, Loc: loc, Desc: uint64(desc)}, nil

	case MsgSelectYesNo:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		desc, err := r.u32()
		if err != nil {
			return short(err)
		}
		return &SelectYesNoPrompt{PlayerID: pid, Desc: uint64(desc)}, nil

	case MsgSelectOption:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(4)
		if err != nil {
			return short(err)
		}
		options := make([]uint64, cnt)
		for i := range options {
			v, err := r.u32()
			if err != nil {
				return short(err)
			}
			options[i] = uint64(v)
		}
		return &SelectOptionPrompt{PlayerID: pid, Options: options}, nil

	case MsgSelectPlace, MsgSelectDisfield:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.u8()
		if err != nil {
			return short(err)
		}
		flag, err := r.u32()
		if err != nil {
			return short(err)
		}
		return &SelectPlacePrompt{Type: msg.Type, PlayerID: pid, Count: cnt, Flag: flag}, nil

	case MsgSelectPosition:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		code, err := r.u32()
		if err != nil {
			return short(err)
		}
		positions, err := r.u8()
		if err != nil {
			return short(err)
		}
		return &SelectPositionPrompt{PlayerID: pid, Code: code, Positions: positions}, nil

	case MsgSelectCounter:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		counterType, err := r.u16()
		if err != nil {
			return short(err)
		}
		count, err := r.u16()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(9)
		if err != nil {
			return short(err)
		}
		cards := make([]CounterCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(false)
			if err != nil {
				return short(err)
			}
			cardCount, err := r.u16()
			if err != nil {
				return short(err)
			}
			cards[i] = CounterCardItem{Code: code, Controller: loc.Controller, Location: loc.Location, Sequence: uint8(loc.Sequence), CounterCount: cardCount}
		}
		return &SelectCounterPrompt{PlayerID: pid, CounterType: counterType, Count: count, Cards: cards}, nil

	case MsgSortCard, MsgSortChain:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(7)
		if err != nil {
			return short(err)
		}
		cards := make([]SortCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return short(err)
			}
			loc, err := r.locInfo(false)
			if err != nil {
				return short(err)
			}
			cards[i] = SortCardItem{Code: code, Controller: loc.Controller, Location: uint32(loc.Location), Sequence: loc.Sequence}
		}
		return &SortCardPrompt{Type: msg.Type, PlayerID: pid, Cards: cards}, nil

	case MsgAnnounceRace:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		count, err := r.u8()
		if err != nil {
			return short(err)
		}
		available, err := r.u32()
		if err != nil {
			return short(err)
		}
		return &AnnounceRacePrompt{PlayerID: pid, Count: count, Available: uint64(available)}, nil

	case MsgAnnounceAttrib:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		count, err := r.u8()
		if err != nil {
			return short(err)
		}
		available, err := r.u32()
		if err != nil {
			return short(err)
		}
		return &AnnounceAttribPrompt{PlayerID: pid, Count: count, Available: available}, nil

	case MsgAnnounceCard:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(4)
		if err != nil {
			return short(err)
		}
		ops := make([]uint64, cnt)
		for i := range ops {
			v, err := r.u32()
			if err != nil {
				return short(err)
			}
			// Classic Fluorohydride/ygopro-core encodes RPN opcodes as 32-bit values
			// (0x40000000..0x40000109), whereas IsDeclarable checks 64-bit EDOPro opcodes.
			if v >= 0x40000000 && v <= 0x40000109 {
				ops[i] = uint64(v) << 32
			} else {
				ops[i] = uint64(v)
			}
		}
		return &AnnounceCardPrompt{PlayerID: pid, Opcodes: ops}, nil

	case MsgAnnounceNumber:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		cnt, err := r.count(4)
		if err != nil {
			return short(err)
		}
		options := make([]uint64, cnt)
		for i := range options {
			v, err := r.u32()
			if err != nil {
				return short(err)
			}
			options[i] = uint64(v)
		}
		return &AnnounceNumberPrompt{PlayerID: pid, Options: options}, nil

	case MsgRockPaperScissors:
		pid, err := r.u8()
		if err != nil {
			return short(err)
		}
		return &RockPaperScissorsPrompt{PlayerID: pid}, nil

	default:
		return nil, fmt.Errorf("protocol: unsupported classic prompt msg type %d", msg.Type)
	}
}

func readClassicBool(r *classicReader) (bool, error) {
	v, err := r.u8()
	return v != 0, err
}

func readClassicSelectCards(r *classicReader, cnt int) ([]SelectCardItem, error) {
	out := make([]SelectCardItem, cnt)
	for i := range out {
		code, err := r.u32()
		if err != nil {
			return nil, err
		}
		loc, err := r.locInfo(true)
		if err != nil {
			return nil, err
		}
		out[i] = SelectCardItem{Code: code, Loc: loc}
	}
	return out, nil
}

func readClassicSumCards(r *classicReader) ([]SumCardItem, error) {
	cnt, err := r.count(11)
	if err != nil {
		return nil, err
	}
	out := make([]SumCardItem, cnt)
	for i := range out {
		code, err := r.u32()
		if err != nil {
			return nil, err
		}
		loc, err := r.locInfo(false)
		if err != nil {
			return nil, err
		}
		param, err := r.u32()
		if err != nil {
			return nil, err
		}
		out[i] = SumCardItem{Code: code, Loc: loc, SumParam: param}
	}
	return out, nil
}

// parseClassicSelectChain decodes classic MSG_SELECT_CHAIN across all Fluorohydride/srvpro variants:
//   - Standard Fluorohydride/ygopro-core & srvpro (11B header: pid, cnt, spe, h0, h1; 14B or 15B entries)
//   - 12B header variants (pid, spe, forced, h0, h1, cnt OR pid, cnt, spe, forced, h0, h1; 12/13/14/15B entries)
func parseClassicSelectChain(body []byte) (Prompt, error) {
	if len(body) < 11 {
		return nil, fmt.Errorf("protocol: classic MSG_SELECT_CHAIN too short (%d bytes)", len(body))
	}

	parseEntries := func(entries []byte, cnt int, entrySize int, headerForced bool) ([]ChainItem, bool, error) {
		r := classicReader{b: entries}
		chains := make([]ChainItem, cnt)
		forcedAny := headerForced
		for i := range chains {
			var clientMode uint8
			switch entrySize {
			case 12:
				// Legacy 12B: code(4), loc(4), desc(4)
			case 13:
				// Classic 13B: flag(1), code(4), loc(4), desc(4)
				flag, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				clientMode = flag
			case 14:
				// Standard Fluorohydride 14B: flag(1), forced(1), code(4), loc(4), desc(4)
				flag, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				forced, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				if forced != 0 {
					forcedAny = true
				}
				clientMode = flag
			case 15:
				// Newer 15B variant: flag(1), forced(1), code(4), loc(4), desc(4), mode(1)
				flag, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				forced, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				if forced != 0 {
					forcedAny = true
				}
				clientMode = flag
			default:
				return nil, false, fmt.Errorf("protocol: unsupported classic chain entry size %d", entrySize)
			}
			code, err := r.u32()
			if err != nil {
				return nil, false, err
			}
			loc, err := r.locInfo(true)
			if err != nil {
				return nil, false, err
			}
			desc, err := r.u32()
			if err != nil {
				return nil, false, err
			}
			if entrySize == 15 {
				mode, err := r.u8()
				if err != nil {
					return nil, false, err
				}
				if mode != 0 {
					clientMode = mode
				}
			}
			chains[i] = ChainItem{Code: code, Loc: loc, Desc: uint64(desc), ClientMode: clientMode}
		}
		return chains, forcedAny, nil
	}

	// 1. Standard upstream Fluorohydride/ygopro-core & srvpro:
	//    [u8 pid][u8 cnt][u8 spe][u32 h0][u32 h1] (11 bytes) + cnt * (14 or 15 bytes)
	{
		pid, cnt, spe := body[0], int(body[1]), body[2]
		hSelf := binary.LittleEndian.Uint32(body[3:7])
		hOpp := binary.LittleEndian.Uint32(body[7:11])
		rem := len(body) - 11
		if cnt == 0 && rem == 0 {
			return &SelectChainPrompt{PlayerID: pid, SpeCount: spe, HintSelf: hSelf, HintOppo: hOpp}, nil
		}
		if cnt > 0 && (rem == cnt*14 || rem == cnt*15) {
			chains, forcedAny, err := parseEntries(body[11:], cnt, rem/cnt, false)
			if err != nil {
				return nil, err
			}
			return &SelectChainPrompt{PlayerID: pid, SpeCount: spe, Forced: forcedAny, HintSelf: hSelf, HintOppo: hOpp, Chains: chains}, nil
		}
	}

	// 2. 12-byte header layout B:
	//    [u8 pid][u8 spe][u8 forced][u32 h0][u32 h1][u8 cnt] (12 bytes) + cnt * (13/14/15 bytes)
	if len(body) >= 12 {
		pid, spe, forced := body[0], body[1], body[2] != 0
		hSelf := binary.LittleEndian.Uint32(body[3:7])
		hOpp := binary.LittleEndian.Uint32(body[7:11])
		cnt := int(body[11])
		rem := len(body) - 12
		if cnt == 0 && rem == 0 {
			return &SelectChainPrompt{PlayerID: pid, SpeCount: spe, Forced: forced, HintSelf: hSelf, HintOppo: hOpp}, nil
		}
		if cnt > 0 && (rem == cnt*13 || rem == cnt*14 || rem == cnt*15) {
			chains, forcedAny, err := parseEntries(body[12:], cnt, rem/cnt, forced)
			if err != nil {
				return nil, err
			}
			return &SelectChainPrompt{PlayerID: pid, SpeCount: spe, Forced: forcedAny, HintSelf: hSelf, HintOppo: hOpp, Chains: chains}, nil
		}
	}

	// 3. 12-byte legacy pre-2020 Fluorohydride header:
	//    [u8 pid][u8 cnt][u8 spe][u8 forced][u32 h0][u32 h1] (12 bytes) + cnt * (12/13/14/15 bytes)
	if len(body) >= 12 {
		pid, cnt, spe, forced := body[0], int(body[1]), body[2], body[3] != 0
		hSelf := binary.LittleEndian.Uint32(body[4:8])
		hOpp := binary.LittleEndian.Uint32(body[8:12])
		rem := len(body) - 12
		if cnt > 0 && (rem == cnt*12 || rem == cnt*13 || rem == cnt*14 || rem == cnt*15) {
			chains, forcedAny, err := parseEntries(body[12:], cnt, rem/cnt, forced)
			if err != nil {
				return nil, err
			}
			return &SelectChainPrompt{PlayerID: pid, SpeCount: spe, Forced: forcedAny, HintSelf: hSelf, HintOppo: hOpp, Chains: chains}, nil
		}
	}

	return nil, fmt.Errorf("protocol: classic MSG_SELECT_CHAIN payload length %d does not match any known layout", len(body))
}

// TranslateResponseForDialect converts a shared EDOPro response into the classic core format.
func TranslateResponseForDialect(prompt Prompt, edoproResp []byte, dialect ProtocolDialect) []byte {
	if dialect.normalized() == DialectEDOPro {
		return edoproResp
	}
	switch p := prompt.(type) {
	case *SelectCardPrompt, *SelectTributePrompt:
		return classicCardResponse(edoproResp)
	case *SelectSumPrompt:
		return classicSumResponse(edoproResp, len(p.MustCards))
	case *SelectUnselectCardPrompt:
		if len(edoproResp) >= 4 {
			first := int32(binary.LittleEndian.Uint32(edoproResp[:4]))
			if first == -1 {
				return append([]byte(nil), edoproResp[:4]...)
			}
			if first == 1 && len(edoproResp) >= 8 {
				idx := int32(binary.LittleEndian.Uint32(edoproResp[4:8]))
				if idx < 0 || idx > 255 {
					return edoproResp
				}
				return []byte{1, byte(idx)}
			}
		}
	case *SortCardPrompt:
		if len(edoproResp) == 4 && int32(binary.LittleEndian.Uint32(edoproResp[:4])) == -1 {
			return []byte{0xff}
		}
		return edoproResp // Classic and EDOPro both accept raw permutation bytes.
	case *SelectCounterPrompt:
		return edoproResp // Existing response encoding is already a little-endian u16 allocation list.
	case *SelectPlacePrompt:
		return edoproResp // Classic and EDOPro use the same 3-byte zone tuples.
	case *AnnounceRacePrompt:
		if len(edoproResp) >= 8 {
			return append([]byte(nil), edoproResp[:4]...)
		}
	}
	return edoproResp
}

func classicSumResponse(resp []byte, mustCount int) []byte {
	base := classicCardResponse(resp)
	if mustCount <= 0 || len(base) == 0 {
		return base
	}
	// Cancel response (-1) stays 4-byte int32(-1).
	if len(base) == 4 && int32(binary.LittleEndian.Uint32(base[:4])) == -1 {
		return base
	}
	selCount := int(base[0])
	if 1+selCount != len(base) || mustCount+selCount > 255 {
		return base
	}
	// Classic Fluorohydride select_with_sum_limit expects bvalue[0] = mcount + selected,
	// bvalue[1..mcount] = 0..mcount-1 (must-card placeholders), followed by selected indices.
	out := make([]byte, 1+mustCount+selCount)
	out[0] = byte(mustCount + selCount)
	for i := 0; i < mustCount; i++ {
		out[1+i] = byte(i)
	}
	copy(out[1+mustCount:], base[1:])
	return out
}

func classicCardResponse(resp []byte) []byte {
	if len(resp) == 0 {
		return resp
	}
	if len(resp) >= 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
		return append([]byte(nil), resp[:4]...)
	}
	countOffset, dataOffset := 0, 4
	if len(resp) >= 8 && binary.LittleEndian.Uint32(resp[:4]) == 0 {
		countOffset, dataOffset = 4, 8
	}
	if countOffset+4 > len(resp) {
		return resp
	}
	cnt := int(binary.LittleEndian.Uint32(resp[countOffset : countOffset+4]))
	if cnt < 0 || cnt > 255 || dataOffset+cnt*4 > len(resp) {
		return resp
	}
	out := make([]byte, 1+cnt)
	out[0] = byte(cnt)
	for i := 0; i < cnt; i++ {
		idx := binary.LittleEndian.Uint32(resp[dataOffset+i*4 : dataOffset+i*4+4])
		if idx > 255 {
			return resp
		}
		out[i+1] = byte(idx)
	}
	return out
}

// ParseLocationQueryClassic parses legacy classic QUERY_* location data. It also accepts
// the v11 length-prefixed query representation used by some srvpro builds.
func ParseLocationQueryClassic(buf []byte) ([]QueriedCard, error) {
	if len(buf) == 0 {
		return nil, nil
	}
	if len(buf) < 4 {
		return nil, fmt.Errorf("protocol: short classic query buffer (%d bytes)", len(buf))
	}
	length := int(binary.LittleEndian.Uint32(buf[:4]))
	if cards, err := parseClassicQueryCards(buf); err == nil {
		return cards, nil
	}
	if length == len(buf)-4 {
		if cards, err := parseClassicQueryCards(buf[4:]); err == nil {
			return cards, nil
		}
		return ParseLocationQuery(buf)
	}
	return nil, fmt.Errorf("protocol: invalid classic location query (%d bytes)", len(buf))
}

func parseClassicQueryCards(body []byte) ([]QueriedCard, error) {
	r := classicReader{b: body}
	var cards []QueriedCard
	for r.rem() > 0 {
		cardLen, err := r.u32()
		if err != nil || cardLen < 4 || cardLen-4 > uint32(r.rem()) {
			return nil, fmt.Errorf("protocol: invalid classic card query length")
		}
		cardBytes, _ := r.take(int(cardLen - 4))
		if len(cardBytes) == 0 {
			cards = append(cards, QueriedCard{Empty: true})
			continue
		}
		cardReader := classicReader{b: cardBytes}
		card, err := parseClassicQueryCard(&cardReader)
		if err != nil {
			return nil, err
		}
		cards = append(cards, card)
	}
	return cards, nil
}

func parseClassicQueryCard(r *classicReader) (QueriedCard, error) {
	var card QueriedCard
	flags, err := r.u32()
	if err != nil {
		return card, err
	}
	if flags == 0 {
		// Classic LEN_HEADER (len==8, flags==0) indicates a present card with no changed
		// or visible fields (e.g. cached RefreshMzone or face-down card), NOT an empty slot.
		return card, nil
	}
	card.Flags = flags
	for _, flag := range []uint32{
		QueryCode, QueryPosition, QueryAlias, QueryType, QueryLevel, QueryRank, QueryAttribute, QueryRace,
		QueryAttack, QueryDefense, QueryBaseAttack, QueryBaseDefense, QueryReason, QueryReasonCard,
		QueryEquipCard, QueryTargetCard, QueryOverlayCard, QueryCounters, QueryOwner, QueryStatus,
		QueryIsPublic, QueryLScale, QueryRScale, QueryLink, QueryIsHidden, QueryCover,
	} {
		if flags&flag == 0 {
			continue
		}
		switch flag {
		case QueryCode:
			card.Code, err = r.u32()
		case QueryPosition:
			var packed uint32
			packed, err = r.u32()
			card.Position = (packed >> 24) & 0xff
		case QueryAlias:
			card.Alias, err = r.u32()
		case QueryType:
			card.Type, err = r.u32()
		case QueryLevel:
			card.Level, err = r.u32()
		case QueryRank:
			card.Rank, err = r.u32()
		case QueryAttribute:
			card.Attribute, err = r.u32()
		case QueryRace:
			var race uint32
			race, err = r.u32()
			card.Race = uint64(race)
		case QueryAttack:
			var v uint32
			v, err = r.u32()
			card.Attack = int32(v)
		case QueryDefense:
			var v uint32
			v, err = r.u32()
			card.Defense = int32(v)
		case QueryBaseAttack:
			var v uint32
			v, err = r.u32()
			card.BaseAttack = int32(v)
		case QueryBaseDefense:
			var v uint32
			v, err = r.u32()
			card.BaseDefense = int32(v)
		case QueryReason, QueryStatus, QueryLScale, QueryRScale, QueryCover:
			var v uint32
			v, err = r.u32()
			switch flag {
			case QueryReason:
				card.Reason = v
			case QueryStatus:
				card.Status = v
			case QueryLScale:
				card.LScale = v
			case QueryRScale:
				card.RScale = v
			case QueryCover:
				card.Cover = v
			}
		case QueryOwner, QueryIsPublic, QueryIsHidden:
			var (
				v uint32
				e error
			)
			if flag == QueryOwner {
				// Classic QUERY_OWNER is an int32_t; EDOPro v11 stores it as u8.
				v, e = r.u32()
			} else {
				var b uint8
				b, e = r.u8()
				v = uint32(b)
			}
			err = e
			switch flag {
			case QueryOwner:
				card.Owner = uint8(v)
			case QueryIsPublic:
				card.IsPublic = uint8(v)
			case QueryIsHidden:
				card.IsHidden = uint8(v)
			}
		case QueryReasonCard, QueryEquipCard:
			loc, e := r.locInfo(true)
			err = e
			if flag == QueryReasonCard {
				card.ReasonCard = loc
			} else {
				card.EquipCard = loc
			}
		case QueryTargetCard:
			var cnt uint32
			cnt, err = r.u32()
			if err == nil && cnt <= uint32(r.rem()/4) {
				card.TargetCards = make([]LocInfo, cnt)
				for i := range card.TargetCards {
					card.TargetCards[i], err = r.locInfo(true)
					if err != nil {
						break
					}
				}
			} else if err == nil {
				err = fmt.Errorf("protocol: invalid classic target count %d", cnt)
			}
		case QueryOverlayCard:
			var cnt uint32
			cnt, err = r.u32()
			if err != nil || cnt > uint32(r.rem()/4) {
				if err == nil {
					err = fmt.Errorf("protocol: invalid classic query list count %d", cnt)
				}
				break
			}
			values := make([]uint32, cnt)
			for i := range values {
				values[i], err = r.u32()
				if err != nil {
					break
				}
			}
			card.Overlays = values
		case QueryCounters:
			var cnt uint32
			cnt, err = r.u32()
			if err != nil || cnt > uint32(r.rem()/4) {
				if err == nil {
					err = fmt.Errorf("protocol: invalid classic counter count %d", cnt)
				}
				break
			}
			card.Counters = make([]uint32, cnt)
			for i := range card.Counters {
				card.Counters[i], err = r.u32()
				if err != nil {
					break
				}
			}
		case QueryLink:
			card.Link, err = r.u32()
			if err == nil {
				card.LinkMarker, err = r.u32()
			}
		}
		if err != nil {
			return card, err
		}
	}
	if r.rem() != 0 {
		return card, fmt.Errorf("protocol: classic query has %d trailing bytes", r.rem())
	}
	return card, nil
}

// DecodeClassicHostInfo decodes the classic HostInfo sent in STOC_JOIN_GAME.
// Standard Fluorohydride/ygopro and mycard/srvpro send 20 bytes; extended builds send 32 bytes.
func DecodeClassicHostInfo(b []byte) (ClassicHostInfo, error) {
	if len(b) < 20 {
		return ClassicHostInfo{}, fmt.Errorf("protocol: short classic HostInfo (%d bytes)", len(b))
	}
	h := ClassicHostInfo{
		LFList:             binary.LittleEndian.Uint32(b[0:4]),
		Rule:               b[4],
		Mode:               b[5],
		DuelRule:           b[6],
		NoCheckDeckContent: b[7],
		NoShuffleDeck:      b[8],
		StartLP:            binary.LittleEndian.Uint32(b[12:16]),
		StartHand:          b[16],
		DrawCount:          b[17],
		TimeLimit:          binary.LittleEndian.Uint16(b[18:20]),
	}
	if len(b) >= 24 {
		h.DuelFlag = binary.LittleEndian.Uint32(b[20:24])
	}
	if len(b) >= 28 {
		h.ForbiddenTypes = binary.LittleEndian.Uint32(b[24:28])
	}
	if len(b) >= 30 {
		h.ExtraRules = binary.LittleEndian.Uint16(b[28:30])
	}
	return h, nil
}

func decodeChatNotice(payload []byte) string {
	var text string
	switch {
	case len(payload) >= 554:
		// EDOPro STOC_Chat2 layout: [u8 type][u8 is_team][40B name][512B msg]
		text = DecodeUTF16Fixed(payload[42:])
	case len(payload) >= 4:
		// Classic YGOPro / srvpro / EDOPro STOC_Chat: [u16 player][UTF-16LE msg...]
		// srvpro trims the buffer to the actual message length rather than padding to 514 bytes.
		text = DecodeUTF16Fixed(payload[2:])
	default:
		text = string(payload)
	}
	out := make([]rune, 0, len(text))
	for _, ch := range text {
		if ch == '\n' || ch == '\r' || ch == '\t' || ch >= 0x20 {
			out = append(out, ch)
		}
	}
	return string(out)
}
