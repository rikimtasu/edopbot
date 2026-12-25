package search

import (
	"testing"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

func buildBenchBoardAndLookup() (*state.BoardState, *CardLookup) {
	cards := map[uint32]*carddb.CardRecord{
		1001: {
			ID: 1001, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3000, DEF: 2500, Level: 10,
			Name:   "Baronne de Fleur",
			Desc:   "1 Tuner + 1+ non-Tuner monsters. Once per turn: You can target 1 card on the field; destroy it. Once while face-up on the field, when a card or effect is activated (Quick Effect): You can negate the activation, and if you do, destroy that card.",
			Scores: [carddb.NumRoles]float64{carddb.IdxOmniNegate: 1.0, carddb.IdxBossPayoff: 0.9},
		},
		1002: {
			ID: 1002, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2400, DEF: 2400, Level: 7,
			Name:   "Kashtira Shangri-Ira",
			Desc:   "2 Level 7 monsters. During each Standby Phase: You can Special Summon 1 Kashtira monster from your Deck.",
			Scores: [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.85, carddb.IdxExtender: 0.7},
		},
		1003: {
			ID: 1003, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 3300, DEF: 2600, Level: 10,
			Name:   "Jizukiru, the Star Destroying Kaiju",
			Desc:   "When a card or effect is activated that targets exactly 1 card (and no other cards) (Quick Effect): You can remove 3 Kaiju Counters from anywhere on the field; negate that effect, and if you do, you can destroy 1 card on the field.",
			Scores: [carddb.NumRoles]float64{carddb.IdxNegate: 0.8, carddb.IdxBossPayoff: 0.7},
		},
		1004: {
			ID: 1004, Type: protocol.TypeMonster | protocol.TypeLink | protocol.TypeEffect, ATK: 1500, Level: 1,
			Name:   "Sky Striker Ace - Shizuku",
			Desc:   "Once per turn, during the End Phase, if this card was Special Summoned this turn: You can add 1 Sky Striker Spell from your Deck to your hand.",
			Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.8, carddb.IdxExtender: 0.6},
		},
		1005: {
			ID: 1005, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 2800, DEF: 2000, Level: 8,
			Name:   "Phantom of Yubel",
			Desc:   "When your opponent activates a monster effect (Quick Effect): You can Tribute this card; the activated effect becomes Destroy 1 Yubel monster in your hand, Deck, or field.",
			Scores: [carddb.NumRoles]float64{carddb.IdxBossPayoff: 0.9},
		},
		2001: {
			ID: 2001, Type: protocol.TypeTrap,
			Name:   "Infinite Impermanence",
			Desc:   "Target 1 face-up monster your opponent controls; negate its effects until the end of this turn.",
			Scores: [carddb.NumRoles]float64{carddb.IdxNegate: 0.9, carddb.IdxHandTrap: 0.9},
		},
		2002: {
			ID: 2002, Type: protocol.TypeSpell | protocol.TypeField,
			Name:   "Kyoutou Waterfront",
			Desc:   "Each time a card(s) is sent from the field to the GY, place 1 Kaiju Counter on this card for each sent card.",
			Scores: [carddb.NumRoles]float64{carddb.IdxStarter: 0.6},
		},
		3001: {
			ID: 3001, Type: protocol.TypeMonster | protocol.TypeEffect, ATK: 0, DEF: 1800, Level: 3,
			Name:     "Ash Blossom & Joyous Spring",
			Desc:     "When a card or effect is activated that includes adding a card from the Deck to the hand (Quick Effect): You can discard this card; negate that effect.",
			RoleMask: carddb.RoleHandTrap,
			Scores:   [carddb.NumRoles]float64{carddb.IdxHandTrap: 1.0, carddb.IdxNegate: 0.8},
		},
	}

	prots := make(map[uint32]ProtectionMask, len(cards))
	monEffs := make(map[uint32]MonsterEffectMask, len(cards))
	for id, cd := range cards {
		cd.InitTextCache()
		prots[id] = CardProtections(cd)
		monEffs[id] = CardMonsterEffects(cd)
	}
	lookup := &CardLookup{
		Cards:            cards,
		Protections:      prots,
		MonsterEffectMap: monEffs,
	}

	st := state.NewBoardState()
	st.Turn = 1
	for p := 0; p < 2; p++ {
		ps := &st.Players[p]
		ps.LP = 8000
		codes := []uint32{1001, 1002, 1003, 1004, 1005}
		for seq, code := range codes {
			ps.MZone[seq] = &state.CardInstance{
				Code:     code,
				Position: protocol.PosFaceUpAttack,
				Attack:   cards[code].ATK,
				Defense:  cards[code].DEF,
				Public:   true,
			}
		}
		ps.SZone[0] = &state.CardInstance{Code: 2001, Position: protocol.PosFaceDownDefense}
		ps.SZone[1] = &state.CardInstance{Code: 2001, Position: protocol.PosFaceDownDefense}
		ps.SZone[2] = &state.CardInstance{Code: 2002, Position: protocol.PosFaceUpAttack, Public: true}
		ps.Hand = []state.CardInstance{
			{Code: 3001}, {Code: 2001}, {Code: 1004}, {Code: 1002}, {Code: 3001},
		}
		ps.Grave = []state.CardInstance{
			{Code: 1001}, {Code: 1004}, {Code: 2001}, {Code: 3001},
		}
	}
	return st, lookup
}

func BenchmarkEvaluateBoard(b *testing.B) {
	st, lookup := buildBenchBoardAndLookup()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = ExtractBoardFeatures(st, 0, lookup)
	}
}
