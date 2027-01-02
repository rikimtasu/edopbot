package search

import (
	"encoding/binary"
	"slices"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// The core decides which plays are possible. These short sequences order
// real offers while a search, an additional summon or a payoff is live.
const (
	martha     = 37343995
	elis       = 16474916
	stella     = 43863925
	sophia     = 5352328
	irene      = 79858629
	aratama    = 16889337
	sakitama   = 67972302
	pax        = 77913594
	vadis      = 77891946
	returnia   = 197042
	mikailis   = 42741437
	kaspitell  = 78135071
	gibrine    = 5530780
	asophiel   = 41524885
	magnifica  = 59242457
	arianna    = 1225009
	ladyLab    = 81497285
	lovelyLab  = 2347656
	welcomeLab = 5380979
	bigWelcome = 92714517
	stovie     = 74018812
	chandra    = 37629703
	raye       = 26077387
	engage     = 63166095
	drones     = 52340444
	widow      = 98338152
	kagari     = 63288573
	shizuku    = 90673288
	hayate     = 8491308
	areaZero   = 50005218
)

func hasPiece(cards []state.CardInstance, codes ...uint32) bool {
	for _, c := range cards {
		if slices.Contains(codes, c.Code) {
			return true
		}
	}
	return false
}

func accessible(ps *state.PlayerState, id uint32) bool {
	if hasPiece(ps.Hand, id) {
		return true
	}
	for _, c := range ps.SZone {
		if c != nil && c.Code == id {
			return true
		}
	}
	return false
}

func sister(code uint32) bool {
	switch code {
	case martha, elis, stella, sophia, irene, mikailis, kaspitell, gibrine, asophiel, magnifica:
		return true
	}
	return false
}

func sisterOnly(ps *state.PlayerState) bool {
	any := false
	for _, c := range ps.MZone {
		if c == nil {
			continue
		}
		if !isFaceUpFieldCard(c) || !sister(c.Code) {
			return false
		}
		any = true
	}
	return any
}

func openMainZones(ps *state.PlayerState) bool {
	for _, c := range ps.MZone[:5] {
		if c != nil {
			return false
		}
	}
	return true
}

func chainSource(st *state.BoardState, me uint8) uint32 {
	if st.PendingEffect != 0 && me == st.SelfPlayer&1 {
		return st.PendingEffect
	}
	if link := st.ResolvingLink(); link != nil {
		if link.Controller&1 == me {
			return link.Code
		}
		return 0
	}
	if n := len(st.CurrentChain); n != 0 && st.CurrentChain[n-1].Controller&1 == me {
		return st.CurrentChain[n-1].Code
	}
	return 0
}

// Avoid committing the normal summon to a face-down body when a face-up
// copy is available and the pending trap requires every monster face-up.
func breaksEngineSet(c protocol.IdleCard, pr *protocol.SelectIdleCmdPrompt, st *state.BoardState) bool {
	me := pr.Player() & 1
	ps := &st.Players[me]
	if st.Turn == 1 && (c.Code == ashBlossom || c.Code == veiler || c.Code == droll || isLingeringDrawHandtrap(c.Code)) {
		return true
	}
	if !idleHasSummonableCode(pr.Summonable, c.Code) {
		return false
	}
	return sister(c.Code) && (accessible(ps, returnia) || accessible(ps, vadis) || hasPiece(ps.Hand, elis, stella)) ||
		c.Code == arianna || c.Code == aratama || c.Code == raye || c.Code == 97522863
}

// At the end of the turn, a reactive trap in hand usually cannot answer
// anything. Keep a free zone, avoid setting duplicate once-per-turn cards,
// and preserve cards that can be used from hand on an empty board.
func defensiveSet(pr *protocol.SelectIdleCmdPrompt, st *state.BoardState, lookup *CardLookup, resp []byte) bool {
	me := pr.Player() & 1
	if st == nil || lookup == nil || st.TurnPlayer != me || pr.CanBP || !pr.CanEP || len(resp) != 4 || binary.LittleEndian.Uint16(resp) != 4 {
		return false
	}
	i := int(binary.LittleEndian.Uint16(resp[2:]))
	if i >= len(pr.SSetable) {
		return false
	}
	code := pr.SSetable[i].Code
	ps := &st.Players[me]
	occupied := 0
	for _, c := range ps.SZone[:5] {
		if c != nil {
			if c.Code == code {
				return false
			}
			occupied++
		}
	}
	if occupied >= 4 || code == evenlyMatched || occupied == 0 && countMZone(*ps) == 0 && hasPiece(ps.Hand, evenlyMatched) {
		return false
	}
	switch code {
	case widow:
		return openMainZones(ps)
	case 91623717:
		return occupied > 0
	case returnia:
		return sisterOnly(ps) && ps.LP > 800
	case vadis:
		return ps.LP > 800
	case bigWelcome, welcomeLab, 95561146, 85888377:
		return true
	}
	cd := lookup.Get(code)
	if cd == nil || cd.Type&protocol.TypeTrap == 0 || strings.Contains(cd.LowerDesc(), "activate this card from your hand") {
		return false
	}
	return cd.Type&protocol.TypeCounter != 0 || lookup.MonsterEffects(code).Has(EffBurnOrTax|EffBattleST|EffNonDestructRemoval|EffNegateMonster)
}

// Use a live action only if the opportunity is already on the board. Never
// replace lethal damage, or force an extension into a lingering draw effect.
func enginePlay(pr *protocol.SelectIdleCmdPrompt, st *state.BoardState, legal [][]byte, lookup *CardLookup) []byte {
	me := pr.Player() & 1
	ps := &st.Players[me]
	if st.TurnPlayer != me || len(st.CurrentChain) != 0 || st.LingeringDrawActive[1-me] != 0 ||
		pr.CanBP && (hasClearBoardLethal(st, me, lookup) || canBreakBoardInBattle(st, me)) {
		return nil
	}
	first := st.Turn == 1 || !pr.CanBP
	var best []byte
	value := 0
	for _, resp := range legal {
		if len(resp) != 4 {
			continue
		}
		cmd := binary.LittleEndian.Uint32(resp)
		i := int(cmd >> 16)
		score := 0
		switch cmd & 0xffff {
		case 0:
			id := pr.Summonable[i].Code
			switch id {
			case aratama:
				score = 75
			case stella:
				if hasPiece(ps.Hand, irene, sophia, martha, elis) {
					score = 74
				}
			case sophia:
				if sisterOnly(ps) {
					score = 71
				}
			case arianna, 97522863, 63198739: // The Man with the Mark, Ether Beryl
				if st.ActivatedThisTurn[id] == 0 {
					score = 72
				}
			case raye:
				if countMZone(*ps) == 0 {
					score = 60
				}
			case 45812361: // Cardcar D after the back row is secure
				if st.Phase == protocol.PhaseMain1 {
					score = 40
				}
			case 33015627, 7733560: // Timelords need a battle to deal damage.
				if pr.CanBP && countMZone(*ps) == 0 {
					score = 66
				}
			}
		case 1:
			c := pr.SpSummonable[i]
			if uint32(c.Location) != protocol.LocationExtra {
				continue
			}
			switch c.Code {
			case magnifica:
				score = 84
			case mikailis:
				if st.ActivatedThisTurn[mikailis] == 0 {
					score = 68
				}
			case kaspitell:
				if st.ActivatedThisTurn[kaspitell] == 0 && first && !hasPiece(ps.Hand, elis) && st.ActivatedThisTurn[elis] == 0 {
					score = 69
				}
			case kagari:
				if hasPiece(ps.Grave, engage) && st.SpecialSummonedThisTurn[kagari] == 0 {
					score = 88
				}
			case shizuku:
				if first && st.SpecialSummonedThisTurn[shizuku] == 0 {
					score = 56
				}
			case hayate:
				if pr.CanBP && st.SpecialSummonedThisTurn[hayate] == 0 && !hasPiece(ps.Grave, engage) {
					score = 58
				}
			}
		case 5:
			a := pr.Activatables[i]
			if isOnFieldCardDisabled(st, me, a.Location, a.Sequence) {
				continue
			}
			if st.ActivatedThisTurn[a.Code] != 0 && a.Code != engage {
				continue
			}
			switch a.Code {
			case potOfExtravagance:
				score = 110 // must be first
			case lightningStorm, featherDuster, raigeki:
				// Preserve the board-breaker's choice of targets and order.
				// Forcing Storm here can spend the only flexible removal first.
				if v, ok := controlActivation(a, pr, st, me, lookup); ok && v > 0 {
					return nil
				}
			case martha:
				if uint32(a.Location) == protocol.LocationHand {
					score = 100
				}
			case pax:
				if ps.LP > 800 {
					score = 87
				}
			case mikailis, kaspitell:
				if uint32(a.Location) == protocol.LocationMZone {
					score = 98
				}
			case stella:
				score = 83
			case elis, sakitama:
				if uint32(a.Location) == protocol.LocationHand {
					score = 79
				}
			case engage:
				score = 108
			case drones:
				if countMZone(*ps) == 0 && !hasPiece(ps.Hand, raye) {
					score = 78
				}
			case 35726888:
				score = 91 // Foolish Burial Goods
			case 70368879:
				if st.Turn == 1 && ps.DeckCount > 1 {
					score = 91
				}
			case 69299029, 56506740:
				if uint32(a.Location) == protocol.LocationHand {
					score = 87
				}
			case 45812361:
				if uint32(a.Location) == protocol.LocationMZone {
					score = 45
				}
			case cardOfDemise:
				if len(ps.Hand) <= 2 && !pr.CanBP {
					score = 70
				}
			case potOfDuality:
				if hasPiece(ps.Hand, 45812361, 33015627, 7733560, 91623717, 18252559, 24068492, 27053506) {
					score = 95
				}
			}
		case 4:
			if faceUpCopy(ps.MZone[:], 45812361) || hasPiece(ps.Hand, cardOfDemise) {
				if cd := lookup.Get(pr.SSetable[i].Code); cd != nil && cd.Type&protocol.TypeTrap != 0 {
					score = 76
				}
			}
		case 6:
			// Hayate needs to battle before Kagari can recover the spell it
			// sends. Save the Main Phase 2 conversion until after the attack.
			if pr.CanBP && countMZone(*ps) == 1 {
				for seq, c := range ps.MZone {
					if c != nil && c.Code == hayate && c.Position&protocol.PosFaceUpAttack != 0 && c.Status&protocol.StatusDisabled == 0 && !wasAttackedThisTurn(st, me, uint32(seq)) {
						score = 90
					}
				}
			}
		}
		if score > value {
			best, value = resp, score
		}
	}
	return best
}

// Marginal value of acquiring the next piece, rather than another copy of
// the starter already used. Applies to the offered pool, never a guessed ID.
func engineTarget(item protocol.SelectCardItem, hint uint64, st *state.BoardState, me uint8) (float64, bool) {
	if item.Loc.Controller&1 != me {
		return 0, false
	}
	ps := &st.Players[me]
	source := chainSource(st, me)
	loc := uint32(item.Loc.Location)
	if (loc == protocol.LocationDeck || source == bigWelcome && (loc == protocol.LocationHand || loc == protocol.LocationGrave)) && (hint == protocol.HintMsgAToHand || hint == protocol.HintMsgSpSummon || hint == protocol.HintMsgSet || hint == protocol.HintMsgToGrave) {
		var order []uint32
		switch source {
		case pax, kaspitell:
			if countMZone(*ps) == 0 && !hasPiece(ps.Hand, martha) && st.ActivatedThisTurn[martha] == 0 {
				order = []uint32{martha, stella, elis, returnia, vadis}
			} else if !st.NormalSummonedThisTurn[me] && hasPiece(ps.Hand, sophia, irene, elis) {
				order = []uint32{stella, elis, returnia, vadis, sophia}
			} else {
				order = []uint32{elis, returnia, vadis, sophia, stella}
			}
		case mikailis:
			order = []uint32{returnia, pax, vadis, 4408198}
		case arianna, stovie, chandra, ladyLab:
			order = []uint32{bigWelcome, welcomeLab, ladyLab, 30748475, stovie, chandra}
		case welcomeLab, bigWelcome:
			order = []uint32{lovelyLab, arianna, ladyLab}
			if source == bigWelcome && countMZone(*ps) == 0 {
				// A lone monster must return to hand. Fetch a Normal Summon
				// for our turn or Lady, whose own effect can put her back.
				order = []uint32{ladyLab, arianna, stovie, chandra}
				if st.TurnPlayer == me && !st.NormalSummonedThisTurn[me] && !hasPiece(ps.Hand, arianna) {
					order = []uint32{arianna, ladyLab, stovie}
				}
			} else if st.TurnPlayer == me && st.ActivatedThisTurn[arianna] == 0 && source != bigWelcome {
				order = []uint32{arianna, lovelyLab, ladyLab}
			}
		case engage, shizuku:
			order = []uint32{engage, widow, drones, 99550630, 51227866, areaZero}
			if countMZone(*ps) == 0 && !hasPiece(ps.Hand, raye, drones) {
				order = []uint32{raye, drones, widow, 99550630}
			}
		case hayate:
			order = []uint32{engage, raye, widow}
		case 35726888:
			order = []uint32{73594093}
		case 97522863, 60411677:
			order = []uint32{69299029, 95561146, 59576447, 85888377}
		case 69299029:
			order = []uint32{95561146, 85888377, 59576447}
		}
		if idx := slices.Index(order, item.Code); idx >= 0 {
			score := 36.0 - 3*float64(idx)
			if hint != protocol.HintMsgSpSummon && (accessible(ps, item.Code) || item.Code != engage && st.ActivatedThisTurn[item.Code] != 0) {
				score -= 22
			}
			return score, true
		}
	}
	if source == kagari && loc == protocol.LocationGrave && item.Code == engage {
		return 40, true
	}
	if source == magnifica && loc&protocol.LocationOverlay != 0 {
		// Keep Mikailis as material for the tag-out; return it for a
		// fresh banish when that effect is actually resolving.
		if item.Code == mikailis {
			if hint == protocol.HintMsgToDeck {
				return 28, true
			}
			if hint == protocol.HintMsgRemoveXyz {
				return -12, true
			}
		}
	}
	if source == areaZero && loc == protocol.LocationMZone && item.Code == shizuku && st.SpecialSummonedThisTurn[shizuku] != 0 {
		return -26, true
	}
	if source == bigWelcome && loc == protocol.LocationMZone && hint == protocol.HintMsgRToHand {
		if item.Code == arianna || item.Code == stovie || item.Code == chandra {
			return 24, true
		}
		if item.Code == lovelyLab || item.Code == ladyLab {
			return -8, true
		}
	}
	return 0, false
}

func sameEngine(a, b *carddb.CardRecord) bool {
	if a == nil || b == nil {
		return false
	}
	for _, x := range a.Setcodes {
		for _, y := range b.Setcodes {
			if x != 0 && y != 0 && x&0xfff == y&0xfff {
				return true
			}
		}
	}
	return b.Name != "" && strings.Contains(a.LowerDesc(), `"`+b.LowerName()+`"`)
}

func wasteEngineActivation(st *state.BoardState, me uint8, a protocol.ActivatableCard, pr *protocol.SelectIdleCmdPrompt, lookup *CardLookup) bool {
	ps, opp := &st.Players[me], &st.Players[1-me]
	switch a.Code {
	case heartsCrypter:
		return uint32(a.Location) == protocol.LocationMZone && countMZone(*opp)+countSZone(*opp) == 0
	case ignisterHiyari:
		return uint32(a.Location) == protocol.LocationMZone && (faceUpCopy(ps.MZone[:], linguriboh) || faceUpCopy(ps.MZone[:], transcode) || faceUpCopy(ps.MZone[:], wicckid))
	case crossout, 12607053, 36361633:
		return true // no opposing activation or attack to answer at idle
	case 24224830:
		return true // preserve it for a monster effect or a declared GY target
	case vadis:
		return st.Turn == 1 && countMZone(*opp) == 0
	case 24068492, 18252559, 27053506, 29843091:
		n := countMZone(*opp)
		score, _ := burnTiming(st, me, a.Code, n, n+countSZone(*opp), false)
		return score <= 0
	case 30748475, 83326048:
		return countMZone(*opp) == 0
	case areaZero:
		if uint32(a.Location) == protocol.LocationSZone && faceUpCopy(ps.MZone[:], shizuku) && countMZone(*ps) == 1 && countSZone(*ps) <= 1 {
			return true
		}
	case drones:
		return !pr.CanBP && faceUpCopy(ps.MZone[:], shizuku)
	case 43898403:
		return countSZone(*opp) == 0
	}
	return false
}

// Do not spend a live end board on a speculative link climb with no opposing
// target. In Main Phase 1 on a battle turn leave the combat planner in charge.
func protectEngineBoard(st *state.BoardState, me uint8, c protocol.IdleCard, pr *protocol.SelectIdleCmdPrompt, lookup *CardLookup) bool {
	if wasteCyberseLink(st, me, c) {
		return true
	}
	if pr.CanBP || uint32(c.Location) != protocol.LocationExtra {
		return false
	}
	ps, opp := &st.Players[me], &st.Players[1-me]
	cd := lookup.Get(c.Code)
	if cd == nil || cd.Type&protocol.TypeLink == 0 {
		return false
	}
	if faceUpCopy(ps.MZone[:], shizuku) && st.SpecialSummonedThisTurn[shizuku] > 0 && countMZone(*ps) == 1 &&
		(c.Code != kagari || !hasPiece(ps.Grave, engage)) {
		return true
	}
	if countMZone(*opp) > 0 || countSZone(*opp) > 0 {
		return false
	}
	if c.Code != kagari && c.Code != shizuku && (faceUpCopy(ps.MZone[:], raye) || faceUpCopy(ps.MZone[:], kagari)) {
		return true
	}
	if sisterOnly(ps) && (accessible(ps, returnia) || faceUpCopy(ps.MZone[:], magnifica)) {
		return true
	}
	return faceUpCopy(ps.MZone[:], lovelyLab) || faceUpCopy(ps.MZone[:], ladyLab)
}
