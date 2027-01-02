package search

import (
	"encoding/binary"
	"slices"

	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

const (
	mathCircular        = 36521307
	mathSigma           = 27182739
	mathNabla           = 53577438
	mathSubtraction     = 16360142
	mathEquation        = 14025912
	finalSigma          = 42632209
	transcode           = 46947713
	wicckid             = 52698008
	crystalHeart        = 61668670
	codeInverted        = 45462149
	linkDecoder         = 30342076
	linguriboh          = 24842059
	terahertz           = 64211118
	parallelExceed      = 71278040
	ignisterAchichi     = 15808381
	ignisterPikari      = 16020923
	ignisterHiyari      = 41306080
	ignisterDoshin      = 78751195
	ignisterDonyoribo   = 14146794
	ignisterBururu      = 42429678
	ignisterDoyon       = 88413677
	microCoder          = 2347477
	aiConnect           = 79015062
	dormouse            = 32061192
	whiteRabbit         = 69272449
	chessyCat           = 96676583
	marchHare           = 20938824
	underground         = 68337209
	tb11                = 57111661
	mtp07               = 94722358
	accesscode          = 86066372
	desavewurm          = 92422871
	mathDivision        = 89743495
	backupIgnister      = 30118811
	wizardIgnister      = 3723262
	cynetMining         = 57160136
	darkInfant          = 74567889
	haggardLizardose    = 9763474
	firewallDragon      = 5043010
	firewallSingularity = 21637210
	darkTemplar         = 97383507
	alliedCodeTalker    = 39138610
	spLittleKnight      = 29301450
)

// Only rank our own offers in the corresponding effect and selection window.
func cyberseTarget(item protocol.SelectCardItem, hint uint64, st *state.BoardState, me uint8, lookup *CardLookup) (float64, bool) {
	if item.Loc.Controller != me {
		return 0, false
	}
	ps := &st.Players[me]
	source := chainSource(st, me)
	if source == terahertz && hint == protocol.HintMsgToGrave {
		// Terahertz itself enables Desavewurm's Spell/Trap negate. On
		// attack turns Division halves a defender and adds an attribute.
		if item.Code == desavewurm && uint32(item.Loc.Location) == protocol.LocationExtra && !hasPiece(ps.Grave, desavewurm) {
			return 51, true
		}
		if st.TurnPlayer == me && st.Turn > 1 && countMZone(st.Players[1-me]) > 0 && item.Code == mathDivision && uint32(item.Loc.Location) == protocol.LocationDeck {
			return 47, true
		}
	}
	if source == accesscode && hint == protocol.HintMsgRemove {
		if uint32(item.Loc.Location) == protocol.LocationGrave {
			return 40, true
		}
		if item.Code == accesscode && uint32(item.Loc.Location) == protocol.LocationMZone {
			return -40, true
		}
	}
	if hint == protocol.HintMsgRemove && (source == underground || source == dormouse || source == marchHare || source == chessyCat || source == whiteBinder || source == tb11) && ps.LP > 300 {
		if liveBanishRevival(lookup.Get(item.Code), st, me) {
			switch item.Code {
			case whiteRabbit:
				return 48, true
			case dormouse:
				return 45, true
			case chessyCat:
				return 42, true
			}
		}
	}
	if hint == protocol.HintMsgSet && (source == whiteRabbit || source == whiteBinder) && st.ActivatedThisTurn[item.Code] == 0 {
		switch item.Code {
		case tb11:
			return 41, true
		case mtp07:
			return 38, true
		}
	}
	// A.I. Connect also summons a DARK reveal. Other attributes cost a
	// body by shuffling it away; prefer an available DARK monster.
	if source == aiConnect && hint == protocol.HintMsgConfirm && uint32(item.Loc.Location) == protocol.LocationHand {
		if cd := lookup.Get(item.Code); cd != nil && cd.Attribute&0x20 != 0 {
			return 45, true
		}
	}
	if uint32(item.Loc.Location) == protocol.LocationDeck {
		switch source {
		case cynetMining, backupIgnister, mtp07:
			if hint == protocol.HintMsgAToHand && !hasPiece(ps.Hand, item.Code) {
				switch item.Code {
				case dormouse:
					if !st.NormalSummonedThisTurn[me] {
						return 47, true
					}
				case wizardIgnister:
					if st.ActivatedThisTurn[wizardIgnister] == 0 && countMZone(*ps) > 0 {
						return 44, true
					}
				case marchHare:
					if st.ActivatedThisTurn[marchHare] == 0 {
						return 41, true
					}
				case whiteRabbit:
					if !st.NormalSummonedThisTurn[me] {
						return 43, true
					}
				}
			}
		case tb11:
			// TB-11 suppresses the summoned monster's effects this turn.
			// Keep the Extra Deck links available for a proper Link Summon.
			if hint == protocol.HintMsgSpSummon && item.Code == chessyCat {
				return 43, true
			}
		case mathCircular:
			// Sigma can return only while we have no monster in an Extra Monster Zone.
			if hint == protocol.HintMsgToGrave && item.Code == mathSigma && ps.MZone[5] == nil && ps.MZone[6] == nil && st.ActivatedThisTurn[mathSigma] == 0 && !hasPiece(ps.Hand, mathSigma) {
				return 48, true
			}
			if hint == protocol.HintMsgAToHand && item.Code == mathEquation && !accessible(ps, mathEquation) && st.ActivatedThisTurn[mathEquation] == 0 {
				return 41, true
			}
		case aiConnect:
			if hint == protocol.HintMsgAToHand && item.Code == mathCircular && !accessible(ps, mathCircular) && st.ActivatedThisTurn[mathCircular] == 0 {
				return 44, true
			}
		case ignisterAchichi:
			if hint == protocol.HintMsgAToHand && item.Code == backupIgnister && !hasPiece(ps.Hand, backupIgnister) {
				return 44, true
			}
			if hint == protocol.HintMsgAToHand && item.Code == ignisterHiyari && !hasPiece(ps.Hand, ignisterHiyari) {
				return 41, true
			}
		}
	}
	if source == transcode && hint == protocol.HintMsgSpSummon && uint32(item.Loc.Location) == protocol.LocationGrave && item.Code == wicckid {
		return 42, true
	}
	return 0, false
}

// Compare only filtered offers. Higher priority acts first: use live field
// effects before spending materials, then finishers, setup and Link climbing.
// Equal priorities retain the core's order. Zero defers to the general policy.
func cybersePlay(p *protocol.SelectIdleCmdPrompt, st *state.BoardState, legal [][]byte, live *LiveContext, lookup *CardLookup) []byte {
	me := p.Player() & 1
	mathEngine := slices.Contains(live.SelfExtraDeck, finalSigma) && slices.Contains(live.SelfMainDeck, mathCircular)
	maliss := slices.Contains(live.SelfExtraDeck, heartsCrypter) && slices.Contains(live.SelfMainDeck, whiteRabbit)
	if !mathEngine && !maliss || st.TurnPlayer != me || len(st.CurrentChain) != 0 || st.LingeringDrawActive[1-me] != 0 {
		return nil
	}
	ps := &st.Players[me]
	if p.CanBP && (hasClearBoardLethal(st, me, lookup) || canBreakBoardInBattle(st, me)) {
		return nil
	}
	var best []byte
	priority := 0
	foes := countMZone(st.Players[1-me]) + countSZone(st.Players[1-me])
	for _, r := range legal {
		if len(r) != 4 {
			continue
		}
		v := binary.LittleEndian.Uint32(r)
		i := int(v >> 16)
		score := 0
		switch v & 0xffff {
		case 0:
			switch p.Summonable[i].Code {
			case dormouse:
				score = 84
			case whiteRabbit:
				score = 81
			case chessyCat:
				score = 68
			case ignisterAchichi, ignisterPikari:
				score = 71
			case mathNabla, mathCircular:
				score = 62
			case ignisterDonyoribo, ignisterBururu, ignisterDoyon, ignisterDoshin, ignisterHiyari:
				score = 57
			}
		case 1:
			c := p.SpSummonable[i]
			switch c.Code {
			case whiteBinder:
				if st.SpecialSummonedThisTurn[whiteBinder] == 0 {
					score = 76
				}
			case heartsCrypter:
				if !faceUpCopy(ps.MZone[:], heartsCrypter) {
					score = 66
					if foes > 0 && malissPayoff(lookup.Get(c.Code), st, me, lookup) > 0 {
						score = 92
					}
				}
			case accesscode:
				if foes > 0 && st.SpecialSummonedThisTurn[accesscode] == 0 {
					score = 77
				}
			case finalSigma, terahertz:
				score = 96
			case transcode:
				if st.ActivatedThisTurn[transcode] == 0 && st.SpecialSummonedThisTurn[transcode] == 0 {
					score = 51
					if hasPiece(ps.Grave, wicckid, linkDecoder, codeInverted, linguriboh) || faceUpCopy(ps.MZone[:], wicckid) {
						score = 65
					}
				}
			case wicckid:
				if st.SpecialSummonedThisTurn[wicckid] == 0 && !faceUpCopy(ps.MZone[:], transcode) && !faceUpCopy(ps.MZone[:], wicckid) {
					score = 55
				}
			case linkDecoder:
				if hasPiece(ps.Hand, parallelExceed) && st.ActivatedThisTurn[parallelExceed] == 0 && countMZone(*ps) == 1 {
					score = 49
				}
			}
		case 5:
			c := p.Activatables[i]
			if c.ClientMode != 0 || isOnFieldCardDisabled(st, me, c.Location, c.Sequence) {
				continue
			}
			if uint32(c.Location) == protocol.LocationMZone {
				switch c.Code {
				case whiteBinder, dormouse, chessyCat:
					score = 100
				case heartsCrypter, accesscode:
					if foes > 0 {
						score = 98
					}
				}
			}
			if score == 0 && st.ActivatedThisTurn[c.Code] > 0 {
				continue
			}
			switch c.Code {
			case underground:
				score = 93
			case marchHare, backupIgnister, wizardIgnister:
				if uint32(c.Location) == protocol.LocationHand {
					score = 82
				}
			case tb11:
				score = 85
			case cynetMining:
				if maliss && !hasPiece(ps.Hand, dormouse, whiteRabbit) && !st.NormalSummonedThisTurn[me] {
					score = 83
				}
			case mathCircular:
				score = 90
			case mathSigma:
				score = 87
			case ignisterDoshin, ignisterHiyari:
				if uint32(c.Location) == protocol.LocationHand {
					score = 80
				}
			case transcode, crystalHeart:
				score = 86
			case aiConnect:
				score = 70
				if hasPiece(ps.Hand, ignisterDonyoribo, mathNabla, microCoder, ignisterDoyon) {
					score = 89
				}
			case mathEquation, mathSubtraction:
				score = 66
			case terahertz:
				score = 98
			}
		}
		if score > priority {
			priority = score
			best = r
		}
	}
	return best
}

func wasteCyberseLink(st *state.BoardState, me uint8, c protocol.IdleCard) bool {
	if uint32(c.Location) != protocol.LocationExtra {
		return false
	}
	ps := &st.Players[me]
	finisher := faceUpCopy(ps.MZone[:], terahertz) || faceUpCopy(ps.MZone[:], finalSigma)
	removal := faceUpCopy(ps.MZone[:], heartsCrypter) || faceUpCopy(ps.MZone[:], accesscode) || faceUpCopy(ps.MZone[:], whiteBinder)
	if finisher || removal {
		switch c.Code {
		case transcode, wicckid, darkInfant, haggardLizardose, firewallDragon, firewallSingularity,
			darkTemplar, alliedCodeTalker, spLittleKnight, heartsCrypter, whiteBinder:
			return true
		case accesscode:
			return !finisher || countMZone(*ps) < 4
		case codeInverted, crystalHeart, linguriboh, linkDecoder:
			if finisher {
				return true
			}
		}
	}
	switch c.Code {
	case transcode:
		return st.ActivatedThisTurn[transcode] > 0 || faceUpCopy(ps.MZone[:], transcode)
	case codeInverted, wicckid, crystalHeart, linguriboh, linkDecoder:
		if faceUpCopy(ps.MZone[:], transcode) && countMZone(*ps) <= 3 {
			return true
		}
		if c.Code == codeInverted || c.Code == crystalHeart {
			return faceUpCopy(ps.MZone[:], wicckid)
		}
	}
	return false
}
