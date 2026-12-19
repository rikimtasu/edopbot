package protocol

import (
	"encoding/binary"
	"fmt"
)

// RawMsg is one decoded core message frame from OCG_DuelGetMessage or STOC_GAME_MSG.
type RawMsg struct {
	Type uint8
	Body []byte
}

// SplitCoreBatch splits a concatenated OCG_DuelGetMessage buffer ([u32 len][u8 type][body])
// into individual RawMsg frames.
func SplitCoreBatch(buf []byte) ([]RawMsg, error) {
	var out []RawMsg
	off := 0
	for off < len(buf) {
		if off+4 > len(buf) {
			return nil, fmt.Errorf("protocol: truncated frame length at offset %d", off)
		}
		frameLen := int(binary.LittleEndian.Uint32(buf[off : off+4]))
		off += 4
		if frameLen < 1 || off+frameLen > len(buf) {
			return nil, fmt.Errorf("protocol: invalid frame length %d at offset %d (total %d)", frameLen, off-4, len(buf))
		}
		out = append(out, RawMsg{
			Type: buf[off],
			Body: buf[off+1 : off+frameLen],
		})
		off += frameLen
	}
	return out, nil
}

// LocInfo is the 10-byte OCG v11.0 location descriptor.
type LocInfo struct {
	Controller uint8
	Location   uint8
	Sequence   uint32
	Position   uint32
}

type byteReader struct {
	b   []byte
	off int
}

func (r *byteReader) rem() int { return len(r.b) - r.off }

func (r *byteReader) readCount(minEntrySize int) (int, error) {
	cnt, err := r.u32()
	if err != nil {
		return 0, err
	}
	if minEntrySize <= 0 {
		minEntrySize = 1
	}
	maxCnt := r.rem() / minEntrySize
	if uint64(cnt) > uint64(maxCnt) {
		return 0, fmt.Errorf("protocol: count %d exceeds remaining %d bytes (min entry %d)", cnt, r.rem(), minEntrySize)
	}
	return int(cnt), nil
}

func (r *byteReader) u8() (uint8, error) {
	if r.off+1 > len(r.b) {
		return 0, fmt.Errorf("protocol: unexpected EOF reading u8 at %d", r.off)
	}
	v := r.b[r.off]
	r.off++
	return v, nil
}

func (r *byteReader) u16() (uint16, error) {
	if r.off+2 > len(r.b) {
		return 0, fmt.Errorf("protocol: unexpected EOF reading u16 at %d", r.off)
	}
	v := binary.LittleEndian.Uint16(r.b[r.off : r.off+2])
	r.off += 2
	return v, nil
}

func (r *byteReader) u32() (uint32, error) {
	if r.off+4 > len(r.b) {
		return 0, fmt.Errorf("protocol: unexpected EOF reading u32 at %d", r.off)
	}
	v := binary.LittleEndian.Uint32(r.b[r.off : r.off+4])
	r.off += 4
	return v, nil
}

func (r *byteReader) u64() (uint64, error) {
	if r.off+8 > len(r.b) {
		return 0, fmt.Errorf("protocol: unexpected EOF reading u64 at %d", r.off)
	}
	v := binary.LittleEndian.Uint64(r.b[r.off : r.off+8])
	r.off += 8
	return v, nil
}

func (r *byteReader) locInfo() (LocInfo, error) {
	con, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	loc, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	seq, err := r.u32()
	if err != nil {
		return LocInfo{}, err
	}
	pos, err := r.u32()
	if err != nil {
		return LocInfo{}, err
	}
	return LocInfo{Controller: con, Location: loc, Sequence: seq, Position: pos}, nil
}

func (r *byteReader) shortLoc() (LocInfo, error) {
	con, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	loc, err := r.u8()
	if err != nil {
		return LocInfo{}, err
	}
	seq, err := r.u32()
	if err != nil {
		return LocInfo{}, err
	}
	return LocInfo{Controller: con, Location: loc, Sequence: seq}, nil
}

// Prompt represents any interactive MSG_SELECT_* / MSG_SORT_* / MSG_ANNOUNCE_* message.
type Prompt interface {
	MsgType() uint8
	Player() uint8
}

// IsPromptMsgType reports whether msgType expects a response via OCG_DuelSetResponse / CTOS_RESPONSE.
func IsPromptMsgType(msgType uint8) bool {
	switch msgType {
	case MsgSelectBattleCmd,
		MsgSelectIdleCmd,
		MsgSelectEffectYN,
		MsgSelectYesNo,
		MsgSelectOption,
		MsgSelectCard,
		MsgSelectChain,
		MsgSelectPlace,
		MsgSelectPosition,
		MsgSelectTribute,
		MsgSortChain,
		MsgSelectCounter,
		MsgSelectSum,
		MsgSelectDisfield,
		MsgSortCard,
		MsgSelectUnselectCard,
		MsgRockPaperScissors,
		MsgAnnounceRace,
		MsgAnnounceAttrib,
		MsgAnnounceCard,
		MsgAnnounceNumber:
		return true
	default:
		return false
	}
}

type IdleCard struct {
	Code       uint32
	Controller uint8
	Location   uint8
	Sequence   uint32
}

type ActivatableCard struct {
	Code       uint32
	Controller uint8
	Location   uint8
	Sequence   uint32
	Desc       uint64
	ClientMode uint8
}

type AttackableCard struct {
	Code             uint32
	Controller       uint8
	Location         uint8
	Sequence         uint8
	DirectAttackable bool
}

type SelectBattleCmdPrompt struct {
	PlayerID     uint8
	Activatables []ActivatableCard
	Attackables  []AttackableCard
	CanM2        bool
	CanEP        bool
}

func (p *SelectBattleCmdPrompt) MsgType() uint8 { return MsgSelectBattleCmd }
func (p *SelectBattleCmdPrompt) Player() uint8  { return p.PlayerID }

type SelectIdleCmdPrompt struct {
	PlayerID     uint8
	Summonable   []IdleCard
	SpSummonable []IdleCard
	Reposable    []IdleCard
	MSetable     []IdleCard
	SSetable     []IdleCard
	Activatables []ActivatableCard
	CanBP        bool
	CanEP        bool
	CanShuffle   bool
}

func (p *SelectIdleCmdPrompt) MsgType() uint8 { return MsgSelectIdleCmd }
func (p *SelectIdleCmdPrompt) Player() uint8  { return p.PlayerID }

type SelectEffectYNPrompt struct {
	PlayerID uint8
	Code     uint32
	Loc      LocInfo
	Desc     uint64
}

func (p *SelectEffectYNPrompt) MsgType() uint8 { return MsgSelectEffectYN }
func (p *SelectEffectYNPrompt) Player() uint8  { return p.PlayerID }

type SelectYesNoPrompt struct {
	PlayerID uint8
	Desc     uint64
}

func (p *SelectYesNoPrompt) MsgType() uint8 { return MsgSelectYesNo }
func (p *SelectYesNoPrompt) Player() uint8  { return p.PlayerID }

type SelectOptionPrompt struct {
	PlayerID uint8
	Options  []uint64
}

func (p *SelectOptionPrompt) MsgType() uint8 { return MsgSelectOption }
func (p *SelectOptionPrompt) Player() uint8  { return p.PlayerID }

type SelectCardItem struct {
	Code uint32
	Loc  LocInfo
}

type SelectCardPrompt struct {
	PlayerID   uint8
	Cancelable bool
	Min        uint32
	Max        uint32
	Cards      []SelectCardItem
}

func (p *SelectCardPrompt) MsgType() uint8 { return MsgSelectCard }
func (p *SelectCardPrompt) Player() uint8  { return p.PlayerID }

type ChainItem struct {
	Code       uint32
	Loc        LocInfo
	Desc       uint64
	ClientMode uint8
}

type SelectChainPrompt struct {
	PlayerID uint8
	SpeCount uint8
	Forced   bool
	HintSelf uint32
	HintOppo uint32
	Chains   []ChainItem
}

func (p *SelectChainPrompt) MsgType() uint8 { return MsgSelectChain }
func (p *SelectChainPrompt) Player() uint8  { return p.PlayerID }

type SelectPlacePrompt struct {
	Type     uint8 // MsgSelectPlace or MsgSelectDisfield
	PlayerID uint8
	Count    uint8
	Flag     uint32
}

func (p *SelectPlacePrompt) MsgType() uint8 { return p.Type }
func (p *SelectPlacePrompt) Player() uint8  { return p.PlayerID }

type SelectPositionPrompt struct {
	PlayerID  uint8
	Code      uint32
	Positions uint8
}

func (p *SelectPositionPrompt) MsgType() uint8 { return MsgSelectPosition }
func (p *SelectPositionPrompt) Player() uint8  { return p.PlayerID }

type TributeCardItem struct {
	Code         uint32
	Controller   uint8
	Location     uint8
	Sequence     uint32
	ReleaseParam uint8
}

type SelectTributePrompt struct {
	PlayerID   uint8
	Cancelable bool
	Min        uint32
	Max        uint32
	Cards      []TributeCardItem
}

func (p *SelectTributePrompt) MsgType() uint8 { return MsgSelectTribute }
func (p *SelectTributePrompt) Player() uint8  { return p.PlayerID }

type SortCardItem struct {
	Code       uint32
	Controller uint8
	Location   uint32
	Sequence   uint32
}

type SortCardPrompt struct {
	Type     uint8 // MsgSortCard or MsgSortChain
	PlayerID uint8
	Cards    []SortCardItem
}

func (p *SortCardPrompt) MsgType() uint8 { return p.Type }
func (p *SortCardPrompt) Player() uint8  { return p.PlayerID }

type CounterCardItem struct {
	Code         uint32
	Controller   uint8
	Location     uint8
	Sequence     uint8
	CounterCount uint16
}

type SelectCounterPrompt struct {
	PlayerID    uint8
	CounterType uint16
	Count       uint16
	Cards       []CounterCardItem
}

func (p *SelectCounterPrompt) MsgType() uint8 { return MsgSelectCounter }
func (p *SelectCounterPrompt) Player() uint8  { return p.PlayerID }

type SumCardItem struct {
	Code     uint32
	Loc      LocInfo
	SumParam uint32
}

type SelectSumPrompt struct {
	PlayerID    uint8
	SelectMode  uint8 // 0 = exact count bounds [min, max]; 1 = flexible (sum >= acc, removing any 1 < acc)
	TargetSum   uint32
	Min         uint32
	Max         uint32
	MustCards   []SumCardItem
	SelectCards []SumCardItem
}

func (p *SelectSumPrompt) MsgType() uint8 { return MsgSelectSum }
func (p *SelectSumPrompt) Player() uint8  { return p.PlayerID }

type SelectUnselectCardPrompt struct {
	PlayerID      uint8
	Finishable    bool
	Cancelable    bool
	Min           uint32
	Max           uint32
	SelectCards   []SelectCardItem
	UnselectCards []SelectCardItem
}

func (p *SelectUnselectCardPrompt) MsgType() uint8 { return MsgSelectUnselectCard }
func (p *SelectUnselectCardPrompt) Player() uint8  { return p.PlayerID }

type RockPaperScissorsPrompt struct {
	PlayerID uint8
}

func (p *RockPaperScissorsPrompt) MsgType() uint8 { return MsgRockPaperScissors }
func (p *RockPaperScissorsPrompt) Player() uint8  { return p.PlayerID }

type AnnounceRacePrompt struct {
	PlayerID  uint8
	Count     uint8
	Available uint64
}

func (p *AnnounceRacePrompt) MsgType() uint8 { return MsgAnnounceRace }
func (p *AnnounceRacePrompt) Player() uint8  { return p.PlayerID }

type AnnounceAttribPrompt struct {
	PlayerID  uint8
	Count     uint8
	Available uint32
}

func (p *AnnounceAttribPrompt) MsgType() uint8 { return MsgAnnounceAttrib }
func (p *AnnounceAttribPrompt) Player() uint8  { return p.PlayerID }

type AnnounceCardPrompt struct {
	PlayerID uint8
	Opcodes  []uint64
}

func (p *AnnounceCardPrompt) MsgType() uint8 { return MsgAnnounceCard }
func (p *AnnounceCardPrompt) Player() uint8  { return p.PlayerID }

type AnnounceNumberPrompt struct {
	PlayerID uint8
	Options  []uint64
}

func (p *AnnounceNumberPrompt) MsgType() uint8 { return MsgAnnounceNumber }
func (p *AnnounceNumberPrompt) Player() uint8  { return p.PlayerID }

// WinMsg represents MSG_WIN (5).
type WinMsg struct {
	Winner uint8
	Reason uint8
}

// ParseWin decodes MSG_WIN (5).
func ParseWin(body []byte) (WinMsg, error) {
	if len(body) < 2 {
		return WinMsg{}, fmt.Errorf("protocol: short MSG_WIN (%d bytes)", len(body))
	}
	return WinMsg{Winner: body[0], Reason: body[1]}, nil
}

// ParseNewTurn decodes MSG_NEW_TURN (40).
func ParseNewTurn(body []byte) (uint8, error) {
	if len(body) < 1 {
		return 0, fmt.Errorf("protocol: short MSG_NEW_TURN (%d bytes)", len(body))
	}
	return body[0], nil
}

// ParseNewPhase decodes MSG_NEW_PHASE (41).
func ParseNewPhase(body []byte) (uint16, error) {
	if len(body) < 2 {
		return 0, fmt.Errorf("protocol: short MSG_NEW_PHASE (%d bytes)", len(body))
	}
	return binary.LittleEndian.Uint16(body[:2]), nil
}

// ParsePrompt decodes an interactive MSG_* frame into a typed Prompt.
func ParsePrompt(msg RawMsg) (Prompt, error) {
	r := byteReader{b: msg.Body}
	switch msg.Type {
	case MsgSelectBattleCmd:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		actCnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		acts := make([]ActivatableCard, actCnt)
		for i := range acts {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			loc, err := r.shortLoc()
			if err != nil {
				return nil, err
			}
			desc, err := r.u64()
			if err != nil {
				return nil, err
			}
			mode, err := r.u8()
			if err != nil {
				return nil, err
			}
			acts[i] = ActivatableCard{
				Code:       code,
				Controller: loc.Controller,
				Location:   loc.Location,
				Sequence:   loc.Sequence,
				Desc:       desc,
				ClientMode: mode,
			}
		}
		atkCnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		atks := make([]AttackableCard, atkCnt)
		for i := range atks {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			con, err := r.u8()
			if err != nil {
				return nil, err
			}
			loc, err := r.u8()
			if err != nil {
				return nil, err
			}
			seq, err := r.u8()
			if err != nil {
				return nil, err
			}
			direct, err := r.u8()
			if err != nil {
				return nil, err
			}
			atks[i] = AttackableCard{
				Code:             code,
				Controller:       con,
				Location:         loc,
				Sequence:         seq,
				DirectAttackable: direct != 0,
			}
		}
		toM2, err := r.u8()
		if err != nil {
			return nil, err
		}
		toEP, err := r.u8()
		if err != nil {
			return nil, err
		}
		return &SelectBattleCmdPrompt{
			PlayerID:     pid,
			Activatables: acts,
			Attackables:  atks,
			CanM2:        toM2 != 0,
			CanEP:        toEP != 0,
		}, nil

	case MsgSelectIdleCmd:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		readIdleList := func() ([]IdleCard, error) {
			cnt, err := r.readCount(4)
			if err != nil {
				return nil, err
			}
			items := make([]IdleCard, cnt)
			for i := range items {
				code, err := r.u32()
				if err != nil {
					return nil, err
				}
				loc, err := r.shortLoc()
				if err != nil {
					return nil, err
				}
				items[i] = IdleCard{
					Code:       code,
					Controller: loc.Controller,
					Location:   loc.Location,
					Sequence:   loc.Sequence,
				}
			}
			return items, nil
		}
		readReposList := func() ([]IdleCard, error) {
			// playerop.cpp writes uint8_t sequence for repositionable_cards
			cnt, err := r.readCount(4)
			if err != nil {
				return nil, err
			}
			items := make([]IdleCard, cnt)
			for i := range items {
				code, err := r.u32()
				if err != nil {
					return nil, err
				}
				con, err := r.u8()
				if err != nil {
					return nil, err
				}
				loc, err := r.u8()
				if err != nil {
					return nil, err
				}
				seq, err := r.u8()
				if err != nil {
					return nil, err
				}
				items[i] = IdleCard{
					Code:       code,
					Controller: con,
					Location:   loc,
					Sequence:   uint32(seq),
				}
			}
			return items, nil
		}
		summon, err := readIdleList()
		if err != nil {
			return nil, err
		}
		spsummon, err := readIdleList()
		if err != nil {
			return nil, err
		}
		repos, err := readReposList()
		if err != nil {
			return nil, err
		}
		mset, err := readIdleList()
		if err != nil {
			return nil, err
		}
		sset, err := readIdleList()
		if err != nil {
			return nil, err
		}
		actCnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		acts := make([]ActivatableCard, actCnt)
		for i := range acts {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			loc, err := r.shortLoc()
			if err != nil {
				return nil, err
			}
			desc, err := r.u64()
			if err != nil {
				return nil, err
			}
			mode, err := r.u8()
			if err != nil {
				return nil, err
			}
			acts[i] = ActivatableCard{
				Code:       code,
				Controller: loc.Controller,
				Location:   loc.Location,
				Sequence:   loc.Sequence,
				Desc:       desc,
				ClientMode: mode,
			}
		}
		toBP, err := r.u8()
		if err != nil {
			return nil, err
		}
		toEP, err := r.u8()
		if err != nil {
			return nil, err
		}
		canShuf, err := r.u8()
		if err != nil {
			return nil, err
		}
		return &SelectIdleCmdPrompt{
			PlayerID:     pid,
			Summonable:   summon,
			SpSummonable: spsummon,
			Reposable:    repos,
			MSetable:     mset,
			SSetable:     sset,
			Activatables: acts,
			CanBP:        toBP != 0,
			CanEP:        toEP != 0,
			CanShuffle:   canShuf != 0,
		}, nil

	case MsgSelectEffectYN:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		code, err := r.u32()
		if err != nil {
			return nil, err
		}
		loc, err := r.locInfo()
		if err != nil {
			return nil, err
		}
		desc, err := r.u64()
		if err != nil {
			return nil, err
		}
		return &SelectEffectYNPrompt{PlayerID: pid, Code: code, Loc: loc, Desc: desc}, nil

	case MsgSelectYesNo:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		desc, err := r.u64()
		if err != nil {
			return nil, err
		}
		return &SelectYesNoPrompt{PlayerID: pid, Desc: desc}, nil

	case MsgSelectOption:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		opts := make([]uint64, cnt)
		for i := range opts {
			v, err := r.u64()
			if err != nil {
				return nil, err
			}
			opts[i] = v
		}
		return &SelectOptionPrompt{PlayerID: pid, Options: opts}, nil

	case MsgSelectCard:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cancelable, err := r.u8()
		if err != nil {
			return nil, err
		}
		minVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		maxVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		cnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		cards := make([]SelectCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			loc, err := r.locInfo()
			if err != nil {
				return nil, err
			}
			cards[i] = SelectCardItem{Code: code, Loc: loc}
		}
		return &SelectCardPrompt{
			PlayerID:   pid,
			Cancelable: cancelable != 0,
			Min:        minVal,
			Max:        maxVal,
			Cards:      cards,
		}, nil

	case MsgSelectChain:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		spe, err := r.u8()
		if err != nil {
			return nil, err
		}
		forced, err := r.u8()
		if err != nil {
			return nil, err
		}
		hSelf, err := r.u32()
		if err != nil {
			return nil, err
		}
		hOppo, err := r.u32()
		if err != nil {
			return nil, err
		}
		cnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		chains := make([]ChainItem, cnt)
		for i := range chains {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			loc, err := r.locInfo()
			if err != nil {
				return nil, err
			}
			desc, err := r.u64()
			if err != nil {
				return nil, err
			}
			mode, err := r.u8()
			if err != nil {
				return nil, err
			}
			chains[i] = ChainItem{Code: code, Loc: loc, Desc: desc, ClientMode: mode}
		}
		return &SelectChainPrompt{
			PlayerID: pid,
			SpeCount: spe,
			Forced:   forced != 0,
			HintSelf: hSelf,
			HintOppo: hOppo,
			Chains:   chains,
		}, nil

	case MsgSelectPlace, MsgSelectDisfield:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		flag, err := r.u32()
		if err != nil {
			return nil, err
		}
		return &SelectPlacePrompt{Type: msg.Type, PlayerID: pid, Count: cnt, Flag: flag}, nil

	case MsgSelectPosition:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		code, err := r.u32()
		if err != nil {
			return nil, err
		}
		pos, err := r.u8()
		if err != nil {
			return nil, err
		}
		return &SelectPositionPrompt{PlayerID: pid, Code: code, Positions: pos}, nil

	case MsgSelectTribute:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cancelable, err := r.u8()
		if err != nil {
			return nil, err
		}
		minVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		maxVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		cnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		cards := make([]TributeCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			loc, err := r.shortLoc()
			if err != nil {
				return nil, err
			}
			rel, err := r.u8()
			if err != nil {
				return nil, err
			}
			cards[i] = TributeCardItem{
				Code:         code,
				Controller:   loc.Controller,
				Location:     loc.Location,
				Sequence:     loc.Sequence,
				ReleaseParam: rel,
			}
		}
		return &SelectTributePrompt{
			PlayerID:   pid,
			Cancelable: cancelable != 0,
			Min:        minVal,
			Max:        maxVal,
			Cards:      cards,
		}, nil

	case MsgSortChain, MsgSortCard:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		cards := make([]SortCardItem, cnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			con, err := r.u8()
			if err != nil {
				return nil, err
			}
			loc, err := r.u32()
			if err != nil {
				return nil, err
			}
			seq, err := r.u32()
			if err != nil {
				return nil, err
			}
			cards[i] = SortCardItem{Code: code, Controller: con, Location: loc, Sequence: seq}
		}
		return &SortCardPrompt{Type: msg.Type, PlayerID: pid, Cards: cards}, nil

	case MsgSelectCounter:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		ctype, err := r.u16()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u16()
		if err != nil {
			return nil, err
		}
		cardCnt, err := r.readCount(4)
		if err != nil {
			return nil, err
		}
		cards := make([]CounterCardItem, cardCnt)
		for i := range cards {
			code, err := r.u32()
			if err != nil {
				return nil, err
			}
			con, err := r.u8()
			if err != nil {
				return nil, err
			}
			loc, err := r.u8()
			if err != nil {
				return nil, err
			}
			seq, err := r.u8()
			if err != nil {
				return nil, err
			}
			cc, err := r.u16()
			if err != nil {
				return nil, err
			}
			cards[i] = CounterCardItem{Code: code, Controller: con, Location: loc, Sequence: seq, CounterCount: cc}
		}
		return &SelectCounterPrompt{PlayerID: pid, CounterType: ctype, Count: cnt, Cards: cards}, nil

	case MsgSelectSum:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		mode, err := r.u8()
		if err != nil {
			return nil, err
		}
		target, err := r.u32()
		if err != nil {
			return nil, err
		}
		minVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		maxVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		readSumList := func() ([]SumCardItem, error) {
			cnt, err := r.readCount(4)
			if err != nil {
				return nil, err
			}
			items := make([]SumCardItem, cnt)
			for i := range items {
				code, err := r.u32()
				if err != nil {
					return nil, err
				}
				loc, err := r.locInfo()
				if err != nil {
					return nil, err
				}
				sp, err := r.u32()
				if err != nil {
					return nil, err
				}
				items[i] = SumCardItem{Code: code, Loc: loc, SumParam: sp}
			}
			return items, nil
		}
		must, err := readSumList()
		if err != nil {
			return nil, err
		}
		sel, err := readSumList()
		if err != nil {
			return nil, err
		}
		return &SelectSumPrompt{
			PlayerID:    pid,
			SelectMode:  mode,
			TargetSum:   target,
			Min:         minVal,
			Max:         maxVal,
			MustCards:   must,
			SelectCards: sel,
		}, nil

	case MsgSelectUnselectCard:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		fin, err := r.u8()
		if err != nil {
			return nil, err
		}
		canc, err := r.u8()
		if err != nil {
			return nil, err
		}
		minVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		maxVal, err := r.u32()
		if err != nil {
			return nil, err
		}
		readItems := func() ([]SelectCardItem, error) {
			cnt, err := r.readCount(4)
			if err != nil {
				return nil, err
			}
			items := make([]SelectCardItem, cnt)
			for i := range items {
				code, err := r.u32()
				if err != nil {
					return nil, err
				}
				loc, err := r.locInfo()
				if err != nil {
					return nil, err
				}
				items[i] = SelectCardItem{Code: code, Loc: loc}
			}
			return items, nil
		}
		sel, err := readItems()
		if err != nil {
			return nil, err
		}
		unsel, err := readItems()
		if err != nil {
			return nil, err
		}
		return &SelectUnselectCardPrompt{
			PlayerID:      pid,
			Finishable:    fin != 0,
			Cancelable:    canc != 0,
			Min:           minVal,
			Max:           maxVal,
			SelectCards:   sel,
			UnselectCards: unsel,
		}, nil

	case MsgRockPaperScissors:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		return &RockPaperScissorsPrompt{PlayerID: pid}, nil

	case MsgAnnounceRace:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		avail, err := r.u64()
		if err != nil {
			return nil, err
		}
		return &AnnounceRacePrompt{PlayerID: pid, Count: cnt, Available: avail}, nil

	case MsgAnnounceAttrib:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		avail, err := r.u32()
		if err != nil {
			return nil, err
		}
		return &AnnounceAttribPrompt{PlayerID: pid, Count: cnt, Available: avail}, nil

	case MsgAnnounceCard:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		ops := make([]uint64, cnt)
		for i := range ops {
			v, err := r.u64()
			if err != nil {
				return nil, err
			}
			ops[i] = v
		}
		return &AnnounceCardPrompt{PlayerID: pid, Opcodes: ops}, nil

	case MsgAnnounceNumber:
		pid, err := r.u8()
		if err != nil {
			return nil, err
		}
		cnt, err := r.u8()
		if err != nil {
			return nil, err
		}
		opts := make([]uint64, cnt)
		for i := range opts {
			v, err := r.u64()
			if err != nil {
				return nil, err
			}
			opts[i] = v
		}
		return &AnnounceNumberPrompt{PlayerID: pid, Options: opts}, nil

	default:
		return nil, fmt.Errorf("protocol: unsupported prompt msg type %d", msg.Type)
	}
}
