package protocol

import (
	"encoding/binary"
	"fmt"
	"math/bits"
)

// DeclarableCard carries the minimal card metadata needed to evaluate MSG_ANNOUNCE_CARD opcodes.
type DeclarableCard struct {
	Code      uint32
	Alias     uint32
	Setcodes  [4]uint16
	Type      uint32
	Attribute uint32
	Race      uint64
}

func appendU32(b []byte, v uint32) []byte {
	return binary.LittleEndian.AppendUint32(b, v)
}

func appendI32(b []byte, v int32) []byte {
	return binary.LittleEndian.AppendUint32(b, uint32(v))
}

func appendU64(b []byte, v uint64) []byte {
	return binary.LittleEndian.AppendUint64(b, v)
}

func appendI16(b []byte, v int16) []byte {
	return binary.LittleEndian.AppendUint16(b, uint16(v))
}

// EncodeCmdResponse encodes an action choice for MSG_SELECT_IDLECMD / MSG_SELECT_BATTLECMD.
func EncodeCmdResponse(cmdType uint16, index uint16) []byte {
	v := uint32(cmdType) | (uint32(index) << 16)
	return appendU32(make([]byte, 0, 4), v)
}

// EncodeI32Response encodes a single 32-bit signed integer response.
func EncodeI32Response(v int32) []byte {
	return appendI32(make([]byte, 0, 4), v)
}

// EncodeCardListResponse encodes the OCG v11.0 parse_response_cards format:
// cancel -> [-1], otherwise [0, count, idx_0, idx_1, ...].
func EncodeCardListResponse(indices []uint32) []byte {
	buf := make([]byte, 0, 8+4*len(indices))
	buf = appendI32(buf, 0)
	buf = appendU32(buf, uint32(len(indices)))
	for _, idx := range indices {
		buf = appendU32(buf, idx)
	}
	return buf
}

// EncodeUnselectCardResponse encodes [1, idx] for MSG_SELECT_UNSELECT_CARD.
func EncodeUnselectCardResponse(idx int32) []byte {
	buf := make([]byte, 0, 8)
	buf = appendI32(buf, 1)
	buf = appendI32(buf, idx)
	return buf
}

// ZoneSelection is one zone coordinate returned for MSG_SELECT_PLACE / MSG_SELECT_DISFIELD.
type ZoneSelection struct {
	Player   uint8
	Location uint8
	Sequence uint8
}

// EncodePlaceResponse encodes one or more 3-byte [player, location, sequence] tuples.
func EncodePlaceResponse(zones []ZoneSelection) []byte {
	buf := make([]byte, 0, 3*len(zones))
	for _, z := range zones {
		buf = append(buf, z.Player, z.Location, z.Sequence)
	}
	return buf
}

// IsDeclarable evaluates MSG_ANNOUNCE_CARD RPN opcodes against a card, matching playerop.cpp.
func IsDeclarable(cd DeclarableCard, opcodes []uint64) bool {
	var stack []int64
	aliasAllowed := false
	tokenAllowed := false

	pop2 := func() (int64, int64, bool) {
		if len(stack) < 2 {
			return 0, 0, false
		}
		rhs := stack[len(stack)-1]
		lhs := stack[len(stack)-2]
		stack = stack[:len(stack)-2]
		return lhs, rhs, true
	}
	pop1 := func() (int64, bool) {
		if len(stack) < 1 {
			return 0, false
		}
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		return v, true
	}

	boolInt := func(b bool) int64 {
		if b {
			return 1
		}
		return 0
	}

	for _, op := range opcodes {
		switch op {
		case OpcodeAdd:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l+r)
			}
		case OpcodeSub:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l-r)
			}
		case OpcodeMul:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l*r)
			}
		case OpcodeDiv:
			if l, r, ok := pop2(); ok && r != 0 {
				stack = append(stack, l/r)
			} else if ok {
				stack = append(stack, 0)
			}
		case OpcodeAnd:
			if l, r, ok := pop2(); ok {
				stack = append(stack, boolInt(l != 0 && r != 0))
			}
		case OpcodeOr:
			if l, r, ok := pop2(); ok {
				stack = append(stack, boolInt(l != 0 || r != 0))
			}
		case OpcodeNeg:
			if v, ok := pop1(); ok {
				stack = append(stack, -v)
			}
		case OpcodeNot:
			if v, ok := pop1(); ok {
				stack = append(stack, boolInt(v == 0))
			}
		case OpcodeBAnd:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l&r)
			}
		case OpcodeBOr:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l|r)
			}
		case OpcodeBXor:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l^r)
			}
		case OpcodeBNot:
			if v, ok := pop1(); ok {
				stack = append(stack, ^v)
			}
		case OpcodeLShift:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l<<uint(r))
			}
		case OpcodeRShift:
			if l, r, ok := pop2(); ok {
				stack = append(stack, l>>uint(r))
			}
		case OpcodeIsCode:
			if v, ok := pop1(); ok {
				stack = append(stack, boolInt(uint32(v) == cd.Code))
			}
		case OpcodeIsType:
			if v, ok := pop1(); ok {
				stack = append(stack, boolInt((uint64(cd.Type)&uint64(v)) != 0))
			}
		case OpcodeIsRace:
			if v, ok := pop1(); ok {
				stack = append(stack, boolInt((cd.Race&uint64(v)) != 0))
			}
		case OpcodeIsAttribute:
			if v, ok := pop1(); ok {
				stack = append(stack, boolInt((uint64(cd.Attribute)&uint64(v)) != 0))
			}
		case OpcodeGetCode:
			stack = append(stack, int64(cd.Code))
		case OpcodeGetType:
			stack = append(stack, int64(cd.Type))
		case OpcodeGetRace:
			stack = append(stack, int64(cd.Race))
		case OpcodeGetAttribute:
			stack = append(stack, int64(cd.Attribute))
		case OpcodeIsSetCard:
			if v, ok := pop1(); ok {
				setCode := uint16(v)
				setType := setCode & 0x0fff
				setSub := setCode & 0xf000
				matched := false
				for _, sc := range cd.Setcodes {
					if sc == 0 {
						continue
					}
					if (sc&0x0fff) == setType && (sc&0xf000&setSub) == setSub {
						matched = true
						break
					}
				}
				stack = append(stack, boolInt(matched))
			}
		case OpcodeAllowAliases:
			aliasAllowed = true
		case OpcodeAllowTokens:
			tokenAllowed = true
		default:
			stack = append(stack, int64(op))
		}
	}

	if len(stack) != 1 || stack[0] == 0 {
		return false
	}
	if cd.Code == CardMarineDolphin || cd.Code == CardTwinkleMoss {
		return true
	}
	isToken := (cd.Type & (TypeMonster | TypeToken)) == (TypeMonster | TypeToken)
	return (aliasAllowed || cd.Alias == 0) && (tokenAllowed || !isToken)
}

const maxLegalSubsetSamples = 64

const maxBacktrackNodes = 20000

// LegalResponses enumerates valid OCG v11.0 response byte slices for any Prompt.
// Subset-combinatorial prompts (SelectCard/Tribute/Sum/Place) are capped to keep search bounded.
func LegalResponses(p Prompt, declarableCards []DeclarableCard) ([][]byte, error) {
	switch pr := p.(type) {
	case *SelectIdleCmdPrompt:
		var out [][]byte
		for i := range pr.Summonable {
			out = append(out, EncodeCmdResponse(0, uint16(i)))
		}
		for i := range pr.SpSummonable {
			out = append(out, EncodeCmdResponse(1, uint16(i)))
		}
		for i := range pr.Reposable {
			out = append(out, EncodeCmdResponse(2, uint16(i)))
		}
		for i := range pr.MSetable {
			out = append(out, EncodeCmdResponse(3, uint16(i)))
		}
		for i := range pr.SSetable {
			out = append(out, EncodeCmdResponse(4, uint16(i)))
		}
		for i := range pr.Activatables {
			out = append(out, EncodeCmdResponse(5, uint16(i)))
		}
		if pr.CanBP {
			out = append(out, EncodeCmdResponse(6, 0))
		}
		if pr.CanEP {
			out = append(out, EncodeCmdResponse(7, 0))
		}
		if pr.CanShuffle {
			out = append(out, EncodeCmdResponse(8, 0))
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("protocol: SelectIdleCmd has zero legal options")
		}
		return out, nil

	case *SelectBattleCmdPrompt:
		var out [][]byte
		for i := range pr.Activatables {
			out = append(out, EncodeCmdResponse(0, uint16(i)))
		}
		for i := range pr.Attackables {
			out = append(out, EncodeCmdResponse(1, uint16(i)))
		}
		if pr.CanM2 {
			out = append(out, EncodeCmdResponse(2, 0))
		}
		if pr.CanEP {
			out = append(out, EncodeCmdResponse(3, 0))
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("protocol: SelectBattleCmd has zero legal options")
		}
		return out, nil

	case *SelectEffectYNPrompt:
		return [][]byte{EncodeI32Response(1), EncodeI32Response(0)}, nil

	case *SelectYesNoPrompt:
		return [][]byte{EncodeI32Response(1), EncodeI32Response(0)}, nil

	case *SelectOptionPrompt:
		out := make([][]byte, len(pr.Options))
		for i := range pr.Options {
			out[i] = EncodeI32Response(int32(i))
		}
		return out, nil

	case *SelectChainPrompt:
		var out [][]byte
		for i := range pr.Chains {
			out = append(out, EncodeI32Response(int32(i)))
		}
		if !pr.Forced {
			out = append(out, EncodeI32Response(-1))
		}
		return out, nil

	case *SelectPositionPrompt:
		var out [][]byte
		for _, pos := range []uint8{0x1, 0x2, 0x4, 0x8} {
			if (pr.Positions & pos) != 0 {
				out = append(out, EncodeI32Response(int32(pos)))
			}
		}
		if len(out) == 0 {
			out = append(out, EncodeI32Response(int32(PosFaceUpAttack)))
		}
		return out, nil

	case *SelectCardPrompt:
		var out [][]byte
		if pr.Cancelable {
			out = append(out, EncodeI32Response(-1))
		}
		n := uint32(len(pr.Cards))
		minSel, maxSel := pr.Min, pr.Max
		if maxSel > n {
			maxSel = n
		}
		if minSel > maxSel {
			minSel = maxSel
		}
		cur := make([]uint32, 0, maxSel)
		nodes := 0
		var bt func(start uint32)
		bt = func(start uint32) {
			nodes++
			if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
				return
			}
			if uint32(len(cur)) >= minSel {
				out = append(out, EncodeCardListResponse(cur))
			}
			if uint32(len(cur)) == maxSel {
				return
			}
			for i := start; i < n; i++ {
				if n-i+uint32(len(cur)) < minSel {
					break
				}
				cur = append(cur, i)
				bt(i + 1)
				cur = cur[:len(cur)-1]
				if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
					return
				}
			}
		}
		if maxSel > 0 {
			bt(0)
		} else if len(out) == 0 {
			out = append(out, EncodeCardListResponse(nil))
		}
		return out, nil

	case *SelectUnselectCardPrompt:
		var out [][]byte
		if pr.Finishable || pr.Cancelable {
			out = append(out, EncodeI32Response(-1))
		}
		total := len(pr.SelectCards) + len(pr.UnselectCards)
		for i := 0; i < total; i++ {
			out = append(out, EncodeUnselectCardResponse(int32(i)))
		}
		return out, nil

	case *SelectTributePrompt:
		var out [][]byte
		if pr.Cancelable {
			out = append(out, EncodeI32Response(-1))
		}
		n := len(pr.Cards)
		maxCap := int(pr.Max)
		if maxCap > n {
			maxCap = n
		}
		cur := make([]uint32, 0, maxCap)
		nodes := 0
		var bt func(start int, weight uint32)
		bt = func(start int, weight uint32) {
			nodes++
			if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
				return
			}
			if weight >= pr.Min && weight <= pr.Max && (len(cur) > 0 || pr.Min == 0) {
				out = append(out, EncodeCardListResponse(cur))
			}
			if weight >= pr.Max {
				return
			}
			for i := start; i < n; i++ {
				cur = append(cur, uint32(i))
				bt(i+1, weight+uint32(pr.Cards[i].ReleaseParam))
				cur = cur[:len(cur)-1]
				if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
					return
				}
			}
		}
		bt(0, 0)
		if len(out) == 0 {
			return nil, fmt.Errorf("protocol: no valid tribute subset (min=%d max=%d cards=%d)", pr.Min, pr.Max, n)
		}
		return out, nil

	case *SelectSumPrompt:
		return legalSelectSumResponses(pr)

	case *SelectPlacePrompt:
		return legalPlaceResponses(pr)

	case *SelectCounterPrompt:
		return legalCounterResponses(pr)

	case *SortCardPrompt:
		n := len(pr.Cards)
		if n == 0 {
			return [][]byte{[]byte{0xff}}, nil
		}
		identity := make([]byte, n)
		reverse := make([]byte, n)
		for i := 0; i < n; i++ {
			identity[i] = byte(i)
			reverse[i] = byte(n - 1 - i)
		}
		if n == 1 {
			return [][]byte{identity}, nil
		}
		return [][]byte{identity, reverse}, nil

	case *RockPaperScissorsPrompt:
		return [][]byte{EncodeI32Response(1), EncodeI32Response(2), EncodeI32Response(3)}, nil

	case *AnnounceRacePrompt:
		return enumerateBitChoices(pr.Available, int(pr.Count), true), nil

	case *AnnounceAttribPrompt:
		return enumerateBitChoices(uint64(pr.Available), int(pr.Count), false), nil

	case *AnnounceNumberPrompt:
		out := make([][]byte, len(pr.Options))
		for i := range pr.Options {
			out[i] = EncodeI32Response(int32(i))
		}
		return out, nil

	case *AnnounceCardPrompt:
		var out [][]byte
		for _, cd := range declarableCards {
			if IsDeclarable(cd, pr.Opcodes) {
				out = append(out, EncodeI32Response(int32(cd.Code)))
				if len(out) >= maxLegalSubsetSamples {
					break
				}
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("protocol: no declarable card found for AnnounceCard")
		}
		return out, nil

	default:
		return nil, fmt.Errorf("protocol: cannot generate responses for %T", p)
	}
}

func legalSelectSumResponses(pr *SelectSumPrompt) ([][]byte, error) {
	n := len(pr.SelectCards)
	if n == 0 {
		return nil, fmt.Errorf("protocol: SelectSum with empty SelectCards")
	}
	oparam := make([]uint32, n)
	for i, c := range pr.SelectCards {
		oparam[i] = c.SumParam
	}

	var mustParams []uint32
	for _, c := range pr.MustCards {
		mustParams = append(mustParams, c.SumParam)
	}

	var out [][]byte
	target := int32(pr.TargetSum & 0xffff)

	if pr.SelectMode == 0 {
		// Exact count bounds [min, max] with select_sum_check1 exact sum
		maxSel := int(pr.Max)
		if maxSel == 0 || maxSel > n {
			maxSel = n
		}
		if maxSel < int(pr.Min) {
			maxSel = int(pr.Min)
		}
		if maxSel > n {
			maxSel = n
		}
		cur := make([]uint32, 0, maxSel)
		nodes := 0
		var bt func(start int)
		bt = func(start int) {
			nodes++
			if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
				return
			}
			if len(cur) >= int(pr.Min) {
				combined := make([]uint32, 0, len(mustParams)+len(cur))
				combined = append(combined, mustParams...)
				for _, idx := range cur {
					combined = append(combined, oparam[idx])
				}
				if selectSumCheck1(combined, 0, target) {
					out = append(out, EncodeCardListResponse(cur))
				}
			}
			if len(cur) == maxSel {
				return
			}
			for i := start; i < n; i++ {
				cur = append(cur, uint32(i))
				bt(i + 1)
				cur = cur[:len(cur)-1]
				if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
					return
				}
			}
		}
		bt(0)
	} else {
		// Flexible mode (max == 0 in playerop.cpp): mx >= acc && sum - mn < acc
		cur := make([]uint32, 0, n)
		nodes := 0
		var bt func(start int)
		bt = func(start int) {
			nodes++
			if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
				return
			}
			if len(cur) > 0 || len(mustParams) > 0 {
				var sum, mx int32
				mn := int32(0x7fffffff)
				checkAdd := func(op uint32) {
					o1 := int32(op & 0xffff)
					o2 := int32(op >> 16)
					ms := o1
					if o2 != 0 && o2 < o1 {
						ms = o2
					}
					sum += ms
					if o2 > o1 {
						mx += o2
					} else {
						mx += o1
					}
					if ms < mn {
						mn = ms
					}
				}
				for _, op := range mustParams {
					checkAdd(op)
				}
				for _, idx := range cur {
					checkAdd(oparam[idx])
				}
				if mx >= target && sum-mn < target {
					out = append(out, EncodeCardListResponse(cur))
				}
				if mx >= target && sum >= target {
					// Adding more items cannot restore sum - mn < target
					return
				}
			}
			for i := start; i < n; i++ {
				cur = append(cur, uint32(i))
				bt(i + 1)
				cur = cur[:len(cur)-1]
				if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
					return
				}
			}
		}
		bt(0)
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("protocol: no valid subset for SelectSum (mode=%d target=%d min=%d max=%d cards=%d)",
			pr.SelectMode, pr.TargetSum, pr.Min, pr.Max, len(pr.SelectCards))
	}
	return out, nil
}

func selectSumCheck1(oparam []uint32, index int, acc int32) bool {
	if acc == 0 || index == len(oparam) {
		return false
	}
	o1 := int32(oparam[index] & 0xffff)
	o2 := int32(oparam[index] >> 16)
	if index == len(oparam)-1 {
		return acc == o1 || acc == o2
	}
	return (acc > o1 && selectSumCheck1(oparam, index+1, acc-o1)) ||
		(o2 > 0 && acc > o2 && selectSumCheck1(oparam, index+1, acc-o2))
}

func legalPlaceResponses(pr *SelectPlacePrompt) ([][]byte, error) {
	// Bit 0 in Flag means selectable; bit 1 means blocked/occupied.
	avail := ^pr.Flag
	var zones []ZoneSelection

	addBits := func(mask uint32, player uint8, loc uint8, seqOffset uint8, maxSeq uint8) {
		for seq := uint8(0); seq <= maxSeq; seq++ {
			if (mask & (1 << seq)) != 0 {
				zones = append(zones, ZoneSelection{
					Player:   player,
					Location: loc,
					Sequence: seqOffset + seq,
				})
			}
		}
	}

	self := pr.PlayerID & 0x1
	oppo := 1 - self
	addBits(avail&0x7f, self, uint8(LocationMZone), 0, 6)
	addBits((avail>>8)&0x3f, self, uint8(LocationSZone), 0, 5)  // SZone 0-4 + Field Spell Zone 5
	addBits((avail>>14)&0x3, self, uint8(LocationSZone), 6, 1)  // pendulum zones 6,7
	addBits((avail>>16)&0x7f, oppo, uint8(LocationMZone), 0, 6)
	addBits((avail>>24)&0x3f, oppo, uint8(LocationSZone), 0, 5) // SZone 0-4 + Field Spell Zone 5
	addBits((avail>>30)&0x3, oppo, uint8(LocationSZone), 6, 1)

	cnt := int(pr.Count)
	if cnt == 0 {
		cnt = 1
	}
	if len(zones) < cnt {
		return nil, fmt.Errorf("protocol: SelectPlace insufficient open zones (%d < %d)", len(zones), cnt)
	}
	if cnt == 1 {
		out := make([][]byte, 0, len(zones))
		for _, z := range zones {
			out = append(out, EncodePlaceResponse([]ZoneSelection{z}))
		}
		return out, nil
	}

	var out [][]byte
	cur := make([]ZoneSelection, 0, cnt)
	var bt func(start int)
	bt = func(start int) {
		if len(out) >= maxLegalSubsetSamples {
			return
		}
		if len(cur) == cnt {
			out = append(out, EncodePlaceResponse(cur))
			return
		}
		for i := start; i < len(zones); i++ {
			cur = append(cur, zones[i])
			bt(i + 1)
			cur = cur[:len(cur)-1]
			if len(out) >= maxLegalSubsetSamples {
				return
			}
		}
	}
	bt(0)
	return out, nil
}

func legalCounterResponses(pr *SelectCounterPrompt) ([][]byte, error) {
	n := len(pr.Cards)
	if n == 0 {
		return nil, fmt.Errorf("protocol: SelectCounter with empty cards")
	}
	alloc := make([]int16, n)
	var out [][]byte
	nodes := 0
	var bt func(idx int, rem uint16)
	bt = func(idx int, rem uint16) {
		nodes++
		if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
			return
		}
		if idx == n-1 {
			if rem <= pr.Cards[idx].CounterCount {
				alloc[idx] = int16(rem)
				buf := make([]byte, 0, 2*n)
				for _, v := range alloc {
					buf = appendI16(buf, v)
				}
				out = append(out, buf)
			}
			return
		}
		maxTake := pr.Cards[idx].CounterCount
		if rem < maxTake {
			maxTake = rem
		}
		for take := uint16(0); take <= maxTake; take++ {
			alloc[idx] = int16(take)
			bt(idx+1, rem-take)
			if len(out) >= maxLegalSubsetSamples || nodes > maxBacktrackNodes {
				return
			}
		}
	}
	bt(0, pr.Count)
	if len(out) == 0 {
		return nil, fmt.Errorf("protocol: SelectCounter cannot allocate %d counters", pr.Count)
	}
	return out, nil
}

func enumerateBitChoices(avail uint64, count int, is64 bool) [][]byte {
	var setBits []uint64
	for b := 0; b < 64; b++ {
		if (avail & (1 << b)) != 0 {
			setBits = append(setBits, 1<<b)
		}
	}
	if count <= 0 || len(setBits) < count || bits.OnesCount64(avail) < count {
		return nil
	}
	var out [][]byte
	var bt func(start, chosen int, mask uint64)
	bt = func(start, chosen int, mask uint64) {
		if len(out) >= maxLegalSubsetSamples {
			return
		}
		if chosen == count {
			if is64 {
				out = append(out, appendU64(make([]byte, 0, 8), mask))
			} else {
				out = append(out, appendU32(make([]byte, 0, 4), uint32(mask)))
			}
			return
		}
		for i := start; i < len(setBits); i++ {
			bt(i+1, chosen+1, mask|setBits[i])
			if len(out) >= maxLegalSubsetSamples {
				return
			}
		}
	}
	bt(0, 0, 0)
	return out
}
