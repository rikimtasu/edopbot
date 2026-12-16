package deckbuilder

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"sort"
	"sync"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

// Turn1Config controls headless Turn-1 test-hand simulations.
type Turn1Config struct {
	Hands           int
	Seed            uint64
	MaxDecisions    int
	OppHandTrapRate float64 // Probability [0..1] that the passive opponent opens 1-2 standard hand traps (0 = pure goldfish)
}

// DeadCardStat reports how often a card remained unused in hand at the end of Turn 1.
type DeadCardStat struct {
	Code      uint32  `json:"code"`
	Name      string  `json:"name"`
	DeadHands int     `json:"dead_hands"`
	DeadRate  float64 `json:"dead_rate"`
	IsBrick   bool    `json:"is_brick"`
}

// HandSample summarizes one simulated opening 5-card Turn-1 test hand.
type HandSample struct {
	HandCodes       []uint32 `json:"hand_codes"`
	HandNames       []string `json:"hand_names"`
	DeadHandCodes   []uint32 `json:"dead_hand_codes,omitempty"`
	ActionsTaken    int      `json:"actions_taken"`
	EndMonsters     int      `json:"end_monsters"`
	EndBackrow      int      `json:"end_backrow"`
	Disruptions     int      `json:"disruptions"`
	Bosses          int      `json:"bosses"`
	EndBoardScore   float64  `json:"end_board_score"`
	Playable        bool     `json:"playable"`
	OppDisrupted    bool     `json:"opp_disrupted,omitempty"`
	PlayedThroughHT bool     `json:"played_through_ht,omitempty"`
}

// Turn1Report aggregates headless Turn-1 simulation statistics across N hands.
type Turn1Report struct {
	HandsSimulated    int            `json:"hands_simulated"`
	PlayableRate      float64        `json:"playable_rate"`
	AvgBoardScore     float64        `json:"avg_board_score"`
	AvgMonsters       float64        `json:"avg_monsters"`
	AvgBackrow        float64        `json:"avg_backrow"`
	AvgDisruptions    float64        `json:"avg_disruptions"`
	AvgBossSummons    float64        `json:"avg_boss_summons"`
	AvgDeadCards      float64        `json:"avg_dead_cards"`
	OppHandTrapRate   float64        `json:"opp_handtrap_rate,omitempty"`
	HandsDisrupted    int            `json:"hands_disrupted,omitempty"`
	PlayThroughHTRate float64        `json:"play_through_ht_rate,omitempty"`
	TopDeadCards      []DeadCardStat `json:"top_dead_cards,omitempty"`
	SampleHands       []HandSample   `json:"sample_hands"`
}

func isBrickCard(cd *carddb.CardRecord) bool {
	if cd == nil {
		return true
	}
	isStarter := cd.RoleMask.Has(carddb.RoleStarter)
	isDraw := cd.RoleMask.Has(carddb.RoleDrawPower)
	isHT := cd.RoleMask.Has(carddb.RoleHandTrap)
	isLowMonster := (cd.Type&protocol.TypeMonster) != 0 &&
		(cd.Type&(protocol.TypeRitual|protocol.TypeSpSummon)) == 0 &&
		cd.Level <= 4 && !isHT
	if isStarter || isDraw || isLowMonster {
		return false
	}
	return !isHT &&
		!cd.RoleMask.Has(carddb.RoleBoardBreaker) &&
		!cd.RoleMask.Has(carddb.RoleExtender) &&
		!cd.RoleMask.Has(carddb.RoleFloodgate) &&
		!cd.RoleMask.Has(carddb.RoleQuickDisruption)
}

// SimulateTurn1 runs N seeded Turn-1 solo test hands in parallel via ocgcore.WorkerPool.
func SimulateTurn1(ctx context.Context, d *Deck, pool *ocgcore.WorkerPool, lookup *search.CardLookup, cfg Turn1Config) (Turn1Report, error) {
	if cfg.Hands <= 0 {
		cfg.Hands = 64
	}
	if cfg.MaxDecisions <= 0 {
		cfg.MaxDecisions = 45
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x1337c0de
	}

	oppHTRate := cfg.OppHandTrapRate
	if oppHTRate < 0 {
		oppHTRate = 0
	}
	if oppHTRate > 1 {
		oppHTRate = 1
	}

	// Passive vanilla opponent deck so Turn-1 combos resolve without opponent chain delays.
	oppDeck := make([]uint32, 40)
	for i := range oppDeck {
		oppDeck[i] = 89631139 // Blue-Eyes White Dragon (vanilla Lv8, zero Turn-0 handtraps)
	}
	// Disruption-enabled opponent deck: opens Ash Blossom (14558127) + Infinite Impermanence (10045474) in top 5.
	oppHTDeck := make([]uint32, 40)
	copy(oppHTDeck, oppDeck)
	oppHTDeck[0] = 14558127 // Ash Blossom & Joyous Spring
	oppHTDeck[1] = 10045474 // Infinite Impermanence

	var decl []protocol.DeclarableCard
	if lookup != nil {
		decl = lookup.Declarable
	}

	results := make([]HandSample, cfg.Hands)
	var mu sync.Mutex
	completed := 0

	err := pool.RunParallel(ctx, cfg.Hands, func(jCtx context.Context, env *ocgcore.Env, idx int) error {
		seedVal := cfg.Seed + uint64(idx+1)*0x9e3779b97f4a7c15
		rng := rand.New(rand.NewSource(int64(seedVal)))

		mainCopy := make([]uint32, len(d.Main))
		copy(mainCopy, d.Main)
		rng.Shuffle(len(mainCopy), func(i, j int) { mainCopy[i], mainCopy[j] = mainCopy[j], mainCopy[i] })

		sample := HandSample{}
		handN := 5
		if len(mainCopy) < handN {
			handN = len(mainCopy)
		}
		sample.HandCodes = append([]uint32(nil), mainCopy[:handN]...)
		for _, c := range sample.HandCodes {
			if cd := lookup.Get(c); cd != nil {
				sample.HandNames = append(sample.HandNames, cd.Name)
			} else {
				sample.HandNames = append(sample.HandNames, "?")
			}
		}

		hasOppHT := oppHTRate > 0 && rng.Float64() < oppHTRate
		p1Deck := oppDeck
		if hasOppHT {
			p1Deck = oppHTDeck
		}
		oppDisruptionsUsed := 0

		dCfg := ocgcore.DuelConfig{
			Seed:      [4]uint64{seedVal ^ 1, seedVal ^ 2, seedVal ^ 3, seedVal ^ 4},
			Flags:     protocol.DuelModeMR5,
			LP:        [2]uint32{8000, 8000},
			StartHand: [2]uint32{5, 5},
			DrawCount: [2]uint32{1, 1},
			MainDeck:  [2][]uint32{mainCopy, p1Deck},
			ExtraDeck: [2][]uint32{d.Extra, nil},
		}

		duel, err := env.NewDuel(dCfg)
		if err != nil {
			return err
		}
		defer duel.Close()

		bs := state.NewBoardState()
		res, err := duel.Step()
		if err != nil {
			return err
		}
		_ = bs.ApplyBatch(res.Messages)

		for step := 0; step < cfg.MaxDecisions; step++ {
			if jCtx.Err() != nil {
				return jCtx.Err()
			}
			if res.Status != ocgcore.StatusAwaiting {
				break
			}
			// Stop once Turn 1 finishes (Turn 2 starts)
			if bs.Turn >= 2 {
				break
			}

			frames, err := protocol.SplitCoreBatch(res.Messages)
			if err != nil {
				break
			}
			var promptFrame *protocol.RawMsg
			for i := len(frames) - 1; i >= 0; i-- {
				if protocol.IsPromptMsgType(frames[i].Type) {
					promptFrame = &frames[i]
					break
				}
			}
			if promptFrame == nil {
				break
			}
			pr, err := protocol.ParsePrompt(*promptFrame)
			if err != nil {
				break
			}
			resps, err := protocol.LegalResponses(pr, decl)
			if err != nil || len(resps) == 0 {
				break
			}

			var choice []byte
			if pr.Player() == 1 {
				if hasOppHT {
					if chainPr, isChain := pr.(*protocol.SelectChainPrompt); isChain {
						if oppDisruptionsUsed == 0 {
							best := math.Inf(-1)
							for _, r := range resps {
								sc := search.ScorePromptAction(pr, r, bs, lookup)
								if sc > best {
									best = sc
									choice = r
								}
							}
							if len(choice) >= 4 && int32(binary.LittleEndian.Uint32(choice[:4])) >= 0 {
								oppDisruptionsUsed++
								sample.OppDisrupted = true
							}
						} else if !chainPr.Forced {
							choice = protocol.EncodeI32Response(-1)
						} else {
							choice = resps[len(resps)-1]
						}
					} else {
						// Resolve follow-up prompts (e.g. Infinite Impermanence targeting) smartly.
						best := math.Inf(-1)
						for _, r := range resps {
							sc := search.ScorePromptAction(pr, r, bs, lookup)
							if sc > best {
								best = sc
								choice = r
							}
						}
					}
				} else {
					// Pure goldfish: opponent always passes.
					choice = resps[len(resps)-1]
				}
			} else {
				best := math.Inf(-1)
				for _, r := range resps {
					sc := search.ScorePromptAction(pr, r, bs, lookup)
					if sc > best {
						best = sc
						choice = r
					}
				}
				// Count productive non-EP/non-shuffle Turn-1 actions
				if _, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle && len(choice) >= 4 {
					cmd := binary.LittleEndian.Uint32(choice[:4]) & 0xffff
					if cmd <= 5 {
						sample.ActionsTaken++
					}
				}
			}

			if err := duel.Respond(choice); err != nil {
				break
			}
			res, err = duel.Step()
			if err != nil {
				break
			}
			_ = bs.ApplyBatch(res.Messages)
		}

		_ = bs.SyncFromDuel(duel)
		p0 := &bs.Players[0]
		for _, m := range p0.MZone {
			if m == nil {
				continue
			}
			sample.EndMonsters++
			if cd := lookup.Get(m.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					sample.Disruptions++
				}
				if cd.RoleMask.Has(carddb.RoleBossPayoff) {
					sample.Bosses++
				}
			}
		}
		for _, s := range p0.SZone {
			if s == nil {
				continue
			}
			sample.EndBackrow++
			if cd := lookup.Get(s.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					sample.Disruptions++
				}
			}
		}
		for _, h := range p0.Hand {
			cd := lookup.Get(h.Code)
			if cd != nil && cd.RoleMask.Has(carddb.RoleHandTrap) {
				sample.Disruptions++
			}
			// Exclude cards intentionally kept in hand as live disruption (HandTrap or QuickDisruption).
			if cd != nil && (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleQuickDisruption)) {
				continue
			}
			if h.Code != 0 {
				sample.DeadHandCodes = append(sample.DeadHandCodes, h.Code)
			}
		}

		sample.EndBoardScore = search.ScoreBoard(bs, 0, lookup)
		sample.Playable = sample.ActionsTaken > 0 && (sample.EndMonsters > 0 || sample.EndBackrow > 0)
		if sample.OppDisrupted {
			sample.PlayedThroughHT = sample.EndMonsters > 0 || sample.Disruptions > 0
		}

		mu.Lock()
		results[idx] = sample
		completed++
		mu.Unlock()
		return nil
	})
	if err != nil {
		return Turn1Report{}, err
	}

	rep := Turn1Report{HandsSimulated: completed}
	if completed == 0 {
		return rep, nil
	}
	var sumScore, sumMon, sumBack, sumDis, sumBoss, sumPlay, sumDead float64
	var disruptedHands, playedThroughHands int
	deadHandsByCode := make(map[uint32]int)
	for i := 0; i < completed; i++ {
		r := results[i]
		sumScore += r.EndBoardScore
		sumMon += float64(r.EndMonsters)
		sumBack += float64(r.EndBackrow)
		sumDis += float64(r.Disruptions)
		sumBoss += float64(r.Bosses)
		sumDead += float64(len(r.DeadHandCodes))
		if r.Playable {
			sumPlay++
		}
		if r.OppDisrupted {
			disruptedHands++
			if r.PlayedThroughHT {
				playedThroughHands++
			}
		}
		if len(r.DeadHandCodes) > 0 {
			seen := make(map[uint32]bool, len(r.DeadHandCodes))
			for _, code := range r.DeadHandCodes {
				if !seen[code] {
					seen[code] = true
					deadHandsByCode[code]++
				}
			}
		}
	}
	fN := float64(completed)
	rep.PlayableRate = sumPlay / fN
	rep.AvgBoardScore = sumScore / fN
	rep.AvgMonsters = sumMon / fN
	rep.AvgBackrow = sumBack / fN
	rep.AvgDisruptions = sumDis / fN
	rep.AvgBossSummons = sumBoss / fN
	rep.AvgDeadCards = sumDead / fN
	rep.OppHandTrapRate = oppHTRate
	rep.HandsDisrupted = disruptedHands
	if disruptedHands > 0 {
		rep.PlayThroughHTRate = float64(playedThroughHands) / float64(disruptedHands)
	}

	if len(deadHandsByCode) > 0 {
		stats := make([]DeadCardStat, 0, len(deadHandsByCode))
		for code, cnt := range deadHandsByCode {
			cd := lookup.Get(code)
			name := ""
			if cd != nil {
				name = cd.Name
			}
			stats = append(stats, DeadCardStat{
				Code:      code,
				Name:      name,
				DeadHands: cnt,
				DeadRate:  float64(cnt) / fN,
				IsBrick:   isBrickCard(cd),
			})
		}
		sort.Slice(stats, func(i, j int) bool {
			if stats[i].DeadRate != stats[j].DeadRate {
				return stats[i].DeadRate > stats[j].DeadRate
			}
			if stats[i].DeadHands != stats[j].DeadHands {
				return stats[i].DeadHands > stats[j].DeadHands
			}
			return stats[i].Code < stats[j].Code
		})
		if len(stats) > 10 {
			stats = stats[:10]
		}
		rep.TopDeadCards = stats
	}

	sampleN := 8
	if completed < sampleN {
		sampleN = completed
	}
	rep.SampleHands = results[:sampleN]
	return rep, nil
}
