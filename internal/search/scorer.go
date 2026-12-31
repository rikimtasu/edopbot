package search

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// ProtectionMask captures common card-text immunity/protection flags parsed from card descriptions.
type ProtectionMask uint16

const (
	ProtUntargetable ProtectionMask = 1 << iota
	ProtEffectIndestructible
	ProtBattleIndestructible
	ProtUnaffected
	ProtGYFloater
	ProtTrapImmune
	ProtActivationLock
	ProtBoardDestroyShield
	ProtReflectBattleDamage
	ProtControllerNoBattleDamage
	ProtOpponentNoBattleDamage
)

const (
	linkMarkerBottomLeft  uint32 = 0x001
	linkMarkerBottom      uint32 = 0x002
	linkMarkerBottomRight uint32 = 0x004
	linkMarkerLeft        uint32 = 0x008
	linkMarkerRight       uint32 = 0x020
	linkMarkerTopLeft     uint32 = 0x040
	linkMarkerTop         uint32 = 0x080
	linkMarkerTopRight    uint32 = 0x100
)

func (m ProtectionMask) Has(flag ProtectionMask) bool { return m&flag != 0 }

// CardProtections parses zero-migration protection and lock flags directly from card text.
func CardProtections(cd *carddb.CardRecord) ProtectionMask {
	if cd == nil {
		return 0
	}
	text := cd.LowerDesc()
	var mask ProtectionMask
	if strings.Contains(text, "cannot be targeted by") ||
		strings.Contains(text, "neither player can target") ||
		strings.Contains(text, "cannot target this card") ||
		strings.Contains(text, "opponent cannot target") {
		mask |= ProtUntargetable
	}
	if strings.Contains(text, "cannot be destroyed by card effects") || strings.Contains(text, "cannot be destroyed by card effect") {
		mask |= ProtEffectIndestructible
	}
	if strings.Contains(text, "cannot be destroyed by battle") {
		mask |= ProtBattleIndestructible
	}
	if strings.Contains(text, "unaffected by trap") {
		mask |= ProtTrapImmune
	}
	if strings.Contains(text, "unaffected by") || strings.Contains(text, "is unaffected") {
		mask |= ProtUnaffected
	}
	if cd.Analysis.Flags.Has(carddb.IRDestroyTrigger) || strings.Contains(text, "if this card is sent to the gy") || strings.Contains(text, "if this card is destroyed") {
		mask |= ProtGYFloater
	}
	// Effect-activation denial / lock (e.g. Abyss Dweller, Knightmare Gryphon, TY-PHON, Rexterm, Anti-Spell).
	if strings.Contains(text, "cannot activate") || strings.Contains(text, "neither player can activate") {
		mask |= ProtActivationLock
	}
	// Board-wide destruction prevention / shield (e.g. Dingirsu, Stardust Dragon, Lord of the Heavenly Prison, Hugin).
	if (strings.Contains(text, "would be destroyed") && strings.Contains(text, "instead")) ||
		(strings.Contains(text, "would destroy a card") && strings.Contains(text, "negate")) ||
		((strings.Contains(text, "cannot be destroyed by card effects") || strings.Contains(text, "cannot be destroyed by card effect")) &&
			(strings.Contains(text, "cards you control") || strings.Contains(text, "monsters you control") || strings.Contains(text, "set cards"))) {
		mask |= ProtBoardDestroyShield
	}
	// Battle-damage reflection (e.g. Yubel, Spirit of Yubel, Loving Defender, Mikanko, Amazoness Swordswoman, Daigusto Sphreez).
	if strings.Contains(text, "your opponent takes any battle damage you would have taken") ||
		strings.Contains(text, "opponent takes any battle damage you would have taken") ||
		strings.Contains(text, "takes any battle damage you would have taken from battles") ||
		strings.Contains(text, "if this card battled an opponent's monster: inflict damage") {
		mask |= ProtReflectBattleDamage
	}
	for _, event := range []string{"attacks involving this card", "battles involving this card"} {
		if hasUnconditionalTextPhrase(text, "you take no battle damage from "+event) {
			mask |= ProtControllerNoBattleDamage
		}
		if hasUnconditionalTextPhrase(text, "your opponent takes no battle damage from "+event) {
			mask |= ProtOpponentNoBattleDamage
		}
		if hasUnconditionalTextPhrase(text, "neither player takes battle damage from "+event) {
			mask |= ProtControllerNoBattleDamage | ProtOpponentNoBattleDamage
		}
	}
	return mask
}

func hasUnconditionalTextPhrase(text, phrase string) bool {
	for _, sentence := range strings.FieldsFunc(text, func(r rune) bool { return r == '.' || r == '\n' }) {
		sentence = strings.ToLower(sentence)
		idx := strings.Index(sentence, phrase)
		if idx < 0 {
			continue
		}
		conditional := false
		for _, word := range strings.Fields(sentence[:idx]) {
			switch strings.Trim(word, ",:()") {
			case "if", "when", "while", "during", "after", "before", "unless", "until", "once", "whenever":
				conditional = true
			}
			if conditional {
				break
			}
		}
		if !conditional {
			return true
		}
	}
	return false
}

// MonsterEffectMask captures deck-agnostic monster effect categories parsed from PSCT text and Lua metadata.
type MonsterEffectMask uint32

// CardEffectMask aliases MonsterEffectMask across Monster, Spell, and Trap cards.
type CardEffectMask = MonsterEffectMask

const (
	EffNonDestructRemoval MonsterEffectMask = 1 << iota // banish, bounce, spin, send to GY, attach as material
	EffControlSteal                                     // take/gain control of opponent's monster
	EffGYDisruption                                     // banish/shuffle/return cards from opponent's GY
	EffSelfDodgeTagOut                                  // quick-effect self-banish/return/tribute dodge or tag-out
	EffSummonLock                                       // restrict opponent Normal/Special Summons
	EffMacroRedirect                                    // redirect cards sent to GY to banished instead
	EffChainLock                                        // opponent cannot activate cards/effects in response
	EffBattleTrickOrLock                                // battle-phase activation lock or damage-step stat swing
	EffBurnOrTax                                        // direct effect damage / LP tax
	EffFlipOrStatDebuff                                 // flip face-down or reduce ATK/DEF (e.g. to 0)
	EffTributeOppRemove                                 // tribute or use opponent's monster as cost/material (Kaiju/Goddess)
	EffNegateSpellTrap                                  // negates Spell and/or Trap cards or effects
	EffNegateMonster                                    // negates monster effects or activations
	EffBackrowRemoval                                   // destroys/banishes/bounces Spell & Trap cards (MST, Cosmic, Duster, Twin Twisters)
	EffSearchTutor                                      // searches or sets a card directly from Deck (ROTA, Bonfire, Trap Trick, Field tutors)
	EffSummonSpell                                      // Fusion/Ritual/Revival/Deck-Summon Spell or Trap (Poly, Super Poly, Reborn, E-Tele)
	EffCounterNegate                                    // Counter Trap or Solemn-style activation/summon negate
	EffBattleST                                         // Battle-Phase Trap or combat Quick-Play Spell (Mirror Force, Evenly, Cylinder, Waboku)
	EffBoardProtectST                                   // Spell/Trap protection shield (Starlight Road, Huge Revolution, Forbidden Lance, Safe Zone)
	EffFloodgateST                                      // Continuous/Field Spell or Trap floodgate (Skill Drain, Gozen, Rivalry, TCBOO, Anti-Spell, Necrovalley)
	EffHandRip                                          // look at / discard / banish / shuffle cards from opponent's hand
	EffSTZonePlaceOrEquip                               // place monster face-up in S/T zone as Continuous Spell/Trap or equip opponent's monster
	EffFaceDownBanish                                   // banish cards face-down (unrecoverable removal: Kashtira, Evenly Matched)
	EffFlipEffect                                       // FLIP effect monster (prefers Set face-down and Flip Summon triggers)
	EffDeckMill                                         // send/excavate/banish cards from the top of Deck (Tearlaments, Lightsworn, Runick)
	EffTokenOrCounter                                   // Special Summon Tokens or place/remove Counters (Adventure, Swordsoul, Endymion)
	EffPendulumScale                                    // Pendulum monster / Pendulum Scale setup
	EffLPGainOrAltWin                                   // LP gain survival or alternate win condition ("you win the Duel")
)

func (m MonsterEffectMask) Has(flag MonsterEffectMask) bool { return m&flag != 0 }

// CardEffects parses zero-migration effect flags for any Monster, Spell, or Trap card.
func CardEffects(cd *carddb.CardRecord) CardEffectMask {
	return CardMonsterEffects(cd)
}

// CardMonsterEffects parses zero-migration Monster, Spell, and Trap effect flags from card text and Lua analysis.
func CardMonsterEffects(cd *carddb.CardRecord) MonsterEffectMask {
	if cd == nil {
		return 0
	}
	text := cd.LowerDesc()
	isSpellOrTrap := (cd.Type & (protocol.TypeSpell | protocol.TypeTrap)) != 0
	isTrap := (cd.Type & protocol.TypeTrap) != 0
	isCounter := (cd.Type & protocol.TypeCounter) != 0
	isContOrField := (cd.Type & (protocol.TypeContinuous | protocol.TypeField)) != 0
	var mask MonsterEffectMask

	// 1. Non-destruction removal (banish, bounce, spin, send to GY, attach as Xyz material)
	if strings.Contains(text, "banish ") || strings.Contains(text, "return it to the hand") ||
		strings.Contains(text, "return that target to the hand") || strings.Contains(text, "return them to the hand") ||
		strings.Contains(text, "return it to the deck") || strings.Contains(text, "shuffle it into the deck") ||
		strings.Contains(text, "shuffle them into the deck") || strings.Contains(text, "send 1 card your opponent controls to the gy") ||
		strings.Contains(text, "send all other cards on the field to the gy") || strings.Contains(text, "send it to the gy") ||
		strings.Contains(text, "to this card as material") || strings.Contains(text, "attach 1 ") {
		mask |= EffNonDestructRemoval
	}
	// 2. Control-stealing
	if strings.Contains(text, "take control of") || strings.Contains(text, "gain control of") || strings.Contains(text, "switch control") {
		mask |= EffControlSteal
	}
	// 3. Graveyard disruption (strictly targeting opponent's or either/any player's GY;
	// avoid false positives on self-GY Fusion/banish cards like Albion the Branded Dragon).
	if (strings.Contains(text, "from either gy") || strings.Contains(text, "in either gy") ||
		strings.Contains(text, "your opponent's gy") || strings.Contains(text, "opponent's graveyard") ||
		strings.Contains(text, "in the gy(s)") || strings.Contains(text, "any gy") || strings.Contains(text, "cards in the gy")) &&
		(strings.Contains(text, "banish") || strings.Contains(text, "shuffle") || strings.Contains(text, "return")) {
		mask |= EffGYDisruption
	}
	// 4. Quick-effect self-dodge / tag-out
	isQuick := strings.Contains(text, "(quick effect)") || strings.Contains(text, "during either player's turn") || strings.Contains(text, "during your opponent's") || strings.Contains(text, "when your opponent activates")
	if isQuick && (strings.Contains(text, "banish both until the end phase") ||
		strings.Contains(text, "banish this card until the") ||
		strings.Contains(text, "return this card to the hand") ||
		strings.Contains(text, "return this card to the extra deck") ||
		strings.Contains(text, "tribute this card") ||
		strings.Contains(text, "immediately after this effect resolves, link summon") ||
		strings.Contains(text, "immediately after this effect resolves, synchro summon") ||
		strings.Contains(text, "immediately after this effect resolves, xyz summon")) {
		mask |= EffSelfDodgeTagOut
	}
	// 5. Summon locks (excluding self-only combo locks like "you cannot special summon")
	if strings.Contains(text, "neither player can special summon") ||
		strings.Contains(text, "neither player can normal or special summon") ||
		strings.Contains(text, "your opponent cannot special summon") ||
		strings.Contains(text, "your opponent cannot summon") ||
		strings.Contains(text, "each player can only special summon") ||
		strings.Contains(text, "can only special summon monster(s) once per turn") ||
		strings.Contains(text, "players cannot special summon") {
		mask |= EffSummonLock
	}
	// 6. Macro-on-legs / GY-to-banish redirect
	if strings.Contains(text, "sent to the gy is banished instead") ||
		strings.Contains(text, "sent to your opponent's gy is banished instead") ||
		strings.Contains(text, "sent to the graveyard is banished instead") {
		mask |= EffMacroRedirect
	}
	// 7. Chain-lock (cannot be responded to)
	if strings.Contains(text, "cannot activate cards or effects in response") ||
		strings.Contains(text, "neither player can activate cards or effects in response") ||
		strings.Contains(text, "cannot be negated") {
		mask |= EffChainLock
	}
	// 8. Battle-phase activation lock or damage-step combat trick
	if strings.Contains(text, "until the end of the damage step") ||
		strings.Contains(text, "during the battle phase, your opponent cannot activate") ||
		strings.Contains(text, "before damage calculation") ||
		(strings.Contains(text, "during damage calculation") && (strings.Contains(text, "gains atk") || strings.Contains(text, "gain atk") || strings.Contains(text, "halve") || strings.Contains(text, "atk becomes"))) {
		mask |= EffBattleTrickOrLock
	}
	// 9. Effect damage / LP burn or tax
	if (strings.Contains(text, "inflict ") && strings.Contains(text, "damage")) ||
		(strings.Contains(text, "must pay ") && strings.Contains(text, "lp to activate")) {
		mask |= EffBurnOrTax
	}
	// 10. Face-down flip / stat debuff
	if strings.Contains(text, "face-down defense position") ||
		strings.Contains(text, "atk becomes 0") ||
		strings.Contains(text, "atk/def become 0") ||
		(strings.Contains(text, "lose ") && strings.Contains(text, " atk")) {
		mask |= EffFlipOrStatDebuff
	}
	// 11. Tribute / use opponent's monster as cost or material
	if (strings.Contains(text, "tribute") && (strings.Contains(text, "your opponent controls") || strings.Contains(text, "opponent's field") || strings.Contains(text, "either field"))) ||
		strings.Contains(text, "also use 1 monster your opponent controls as") ||
		strings.Contains(text, "use 1 monster your opponent controls as") ||
		strings.Contains(text, "using monsters from either field as fusion material") ||
		strings.Contains(text, "from either field as fusion material") {
		mask |= EffTributeOppRemove
	}
	// 12. Negate scope (Spell/Trap vs Monster)
	hasNegateWord := strings.Contains(text, "negate the activation") || strings.Contains(text, "negate that effect") || strings.Contains(text, "negate its effects") || strings.Contains(text, "negate the effects") || strings.Contains(text, "negate the summon") || strings.Contains(text, "negate the special summon") ||
		strings.Contains(text, "the activated effect becomes")
	if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleOmniNegate) {
		mask |= EffNegateSpellTrap | EffNegateMonster
	} else if hasNegateWord {
		if strings.Contains(text, "spell/trap") || strings.Contains(text, "spell card") || strings.Contains(text, "trap card") || strings.Contains(text, "spell effect") || strings.Contains(text, "card or effect") {
			mask |= EffNegateSpellTrap
		}
		if strings.Contains(text, "monster effect") || strings.Contains(text, "monster's effect") || strings.Contains(text, "effect monster") || strings.Contains(text, "card or effect") || strings.Contains(text, "negate the summon") || strings.Contains(text, "negate the special summon") {
			mask |= EffNegateMonster
		}
	}

	// 13. Spell/Trap Backrow Removal (MST, Cosmic Cyclone, Twin Twisters, Feather Duster, Heavy Storm, Olenoides)
	// Require actual field S/T removal phrasing so cards that search/set/send archetype Spell/Traps from Deck
	// (e.g. Bystial Saronir, Unchained Soul of Sharvara) are NOT falsely flagged as backrow removal.
	if strings.Contains(text, "destroy 1 spell/trap") ||
		strings.Contains(text, "destroy 1 spell or trap") ||
		strings.Contains(text, "destroy all spells and traps") ||
		strings.Contains(text, "destroy all spell and trap") ||
		strings.Contains(text, "destroy as many spells and traps") ||
		strings.Contains(text, "destroy up to 2 spells/traps") ||
		strings.Contains(text, "destroy up to 2 spell/trap") ||
		strings.Contains(text, "banish 1 spell/trap") ||
		strings.Contains(text, "banish all spells and traps") ||
		strings.Contains(text, "return all spells and traps") ||
		strings.Contains(text, "return all spell and trap") ||
		strings.Contains(text, "shuffle all spells and traps") ||
		((strings.Contains(text, "target 1 spell/trap") || strings.Contains(text, "target up to 2 spells/traps") ||
			strings.Contains(text, "target 1 spell or trap") || strings.Contains(text, "spell/trap on the field") ||
			strings.Contains(text, "spell/trap your opponent controls") || strings.Contains(text, "spells/traps on the field") ||
			strings.Contains(text, "spells/traps your opponent controls")) &&
			(strings.Contains(text, "destroy") || strings.Contains(text, "banish") || strings.Contains(text, "return") || strings.Contains(text, "shuffle"))) {
		mask |= EffBackrowRemoval
	}
	// 14. Search / Tutor Spells & Traps (ROTA, Bonfire, Trap Trick, archetype Field/Continuous searchers)
	if isSpellOrTrap && (strings.Contains(text, "from your deck to your hand") ||
		strings.Contains(text, "directly from your deck") ||
		(strings.Contains(text, "add 1 ") && strings.Contains(text, "from your deck"))) {
		mask |= EffSearchTutor
	}
	// 15. Fusion / Ritual / Revival / Deck-Summon Spells & Traps (Poly, Super Poly, Reborn, E-Tele, Call of the Haunted)
	if isSpellOrTrap && (strings.Contains(text, "fusion summon") ||
		strings.Contains(text, "ritual summon") ||
		strings.Contains(text, "special summon 1 ") ||
		strings.Contains(text, "special summon it") ||
		strings.Contains(text, "special summon that target")) {
		mask |= EffSummonSpell
	}
	// 16. Counter Trap / Solemn-style activation or summon negate
	if isCounter && (hasNegateWord || cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5) {
		mask |= EffCounterNegate
	}
	// 17. Battle-Phase Traps & combat Quick-Play Spells (Mirror Force, Magic Cylinder, Waboku, Threatening Roar, Evenly Matched)
	if isSpellOrTrap && (strings.Contains(text, "when an opponent's monster declares an attack") ||
		strings.Contains(text, "at the end of the battle phase") ||
		strings.Contains(text, "your opponent cannot declare an attack") ||
		strings.Contains(text, "take no battle damage") ||
		strings.Contains(text, "negate the attack") ||
		(isTrap && strings.Contains(text, "battle phase"))) {
		mask |= EffBattleST
	}
	// 18. Board-Protection / Immunity Spells & Traps (Starlight Road, Huge Revolution, My Body as a Shield, Forbidden Lance, Safe Zone)
	if isSpellOrTrap && ((strings.Contains(text, "unaffected by") && !strings.Contains(text, "opponent's monsters are unaffected")) ||
		(strings.Contains(text, "would destroy") && (strings.Contains(text, "negate") || strings.Contains(text, "instead"))) ||
		(strings.Contains(text, "cannot be destroyed by") && (strings.Contains(text, "you control") || strings.Contains(text, "that target") || strings.Contains(text, "equipped monster"))) ||
		(strings.Contains(text, "cannot be targeted by") && (strings.Contains(text, "you control") || strings.Contains(text, "that target")))) {
		mask |= EffBoardProtectST
	}
	// 19. Continuous / Field Spell or Trap Floodgates (Skill Drain, Gozen, Rivalry, TCBOO, Anti-Spell, Necrovalley, Royal Decree)
	if isSpellOrTrap && (isContOrField || isTrap) &&
		(cd.RoleMask.Has(carddb.RoleFloodgate) || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
			strings.Contains(text, "negate the effects of all face-up monsters") ||
			strings.Contains(text, "each player can only control 1") ||
			strings.Contains(text, "both players must set spell cards") ||
			strings.Contains(text, "cards in the gy cannot be banished") ||
			strings.Contains(text, "negate all other trap effects") ||
			mask.Has(EffSummonLock|EffMacroRedirect)) {
		mask |= EffFloodgateST
	}
	// 20. Hand-rip / hand-knowledge effects (Triple Tactics Talent, Lovely Labrynth, Mind Crush, Appointer, Sillva)
	if strings.Contains(text, "look at your opponent's hand") ||
		strings.Contains(text, "discard 1 random card") ||
		strings.Contains(text, "discard 2 random cards") ||
		strings.Contains(text, "from your opponent's hand") && (strings.Contains(text, "discard") || strings.Contains(text, "banish") || strings.Contains(text, "send") || strings.Contains(text, "destroy") || strings.Contains(text, "shuffle")) ||
		(strings.Contains(text, "declare 1 card name") && strings.Contains(text, "hand")) {
		mask |= EffHandRip
	}
	// 21. Place monster in S/T Zone as Continuous Spell/Trap or Equip opponent's monster (Snake-Eye Flamberge, Centur-Ion, Relinquished, Mikanko)
	if (strings.Contains(text, "spell & trap zone as a continuous") || strings.Contains(text, "spell & trap zone as continuous")) ||
		strings.Contains(text, "equip that target to this card") ||
		(strings.Contains(text, "equip ") && strings.Contains(text, "opponent controls") && strings.Contains(text, "to this card")) {
		mask |= EffSTZonePlaceOrEquip
		if strings.Contains(text, "opponent controls") || strings.Contains(text, "on the field") || strings.Contains(text, "either field") {
			mask |= EffNonDestructRemoval
		}
	}
	// 22. Face-down banish (Kashtira Fenrir/Arise-Heart, Evenly Matched, Pot of Desires/Extravagance)
	if strings.Contains(text, "banish it face-down") ||
		strings.Contains(text, "banish them face-down") ||
		strings.Contains(text, "banished face-down") ||
		(strings.Contains(text, "banish ") && strings.Contains(text, "face-down")) {
		mask |= EffFaceDownBanish
		if !strings.Contains(text, "from the top of your deck, face-down") && !strings.Contains(text, "from your extra deck, face-down") {
			mask |= EffNonDestructRemoval
		}
	}
	// 23. Flip-effect monster (Subterror, Shaddoll, Mimighoul, Jar cards)
	if (cd.Type&protocol.TypeFlip) != 0 || strings.Contains(text, "flip:") {
		mask |= EffFlipEffect
	}
	// 24. Self-mill / Deck-mill (Tearlaments, Lightsworn, Ishizu, Runick)
	if (strings.Contains(text, "send the top ") && strings.Contains(text, "deck to the gy")) ||
		(strings.Contains(text, "banish the top ") && strings.Contains(text, "deck")) ||
		(strings.Contains(text, "excavate the top ") && strings.Contains(text, "send")) {
		mask |= EffDeckMill
	}
	// 25. Token generators & Counter engines (Adventure, Swordsoul, Scapegoat, Endymion, Six Samurai)
	if (strings.Contains(text, "special summon") && strings.Contains(text, "token")) ||
		(strings.Contains(text, "place ") && strings.Contains(text, " counter")) ||
		(strings.Contains(text, "remove ") && strings.Contains(text, " counter")) {
		mask |= EffTokenOrCounter
	}
	// 26. Pendulum Scale / Pendulum Monster
	if (cd.Type & protocol.TypePendulum) != 0 {
		mask |= EffPendulumScale
	}
	// 27. LP gain survival or Alternate Win Condition (Exodia, Final Countdown, Destiny Board, Aromage, Ghost Sister)
	if strings.Contains(text, "you win the duel") ||
		(strings.Contains(text, "gain ") && strings.Contains(text, " lp")) {
		mask |= EffLPGainOrAltWin
	}

	// Augment with parsed Lua script signals when present.
	flags := cd.Analysis.Flags
	if flags.Has(carddb.IRSearch) {
		mask |= EffSearchTutor
	}
	if isSpellOrTrap && flags.Has(carddb.IRSpecialSummon) {
		mask |= EffSummonSpell
	}
	if flags.Has(carddb.IRBackrowOnly) {
		mask |= EffBackrowRemoval
	}
	if flags.Has(carddb.IRDamage) {
		mask |= EffBurnOrTax
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.Flags.Has(carddb.IRMonsterNegate) && ef.Locations&protocol.LocationMZone != 0 {
			mask |= EffNegateMonster
		}
		if ef.NonDestructionRemoval {
			mask |= EffNonDestructRemoval
		}
		allBodies := ef.TargetBody + " " + ef.OperationBody + " " + ef.CostBody
		if strings.Contains(allBodies, "Duel.GetControl") {
			mask |= EffControlSteal
		}
		if strings.Contains(allBodies, "SetChainLimit") {
			mask |= EffChainLock
		}
		if strings.Contains(allBodies, "Duel.Damage") {
			mask |= EffBurnOrTax
		}
		if strings.Contains(ef.CodeExpr, "EFFECT_LEAVE_FIELD_REDIRECT") && strings.Contains(ef.ValueBody, "LOCATION_REMOVED") {
			mask |= EffMacroRedirect
		}
		if !ef.IsPlayerLock && (strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_SPECIAL_SUMMON") || strings.Contains(ef.CodeExpr, "EFFECT_SPSUMMON_LIMIT")) {
			mask |= EffSummonLock
		}
		if isSpellOrTrap && strings.Contains(ef.CodeExpr, "EVENT_ATTACK_ANNOUNCE") {
			mask |= EffBattleST
		}
		if isCounter && (strings.Contains(ef.CategoryExpr, "CATEGORY_NEGATE") || strings.Contains(ef.CategoryExpr, "CATEGORY_DISABLE_SUMMON")) {
			mask |= EffCounterNegate
		}
		if strings.Contains(allBodies, "Duel.Win") || strings.Contains(allBodies, "Duel.Recover") {
			mask |= EffLPGainOrAltWin
		}
		if strings.Contains(allBodies, "Duel.DiscardDeck") {
			mask |= EffDeckMill
		}
		if strings.Contains(allBodies, "Duel.Equip") && strings.Contains(allBodies, "LOCATION_MZONE") {
			mask |= EffSTZonePlaceOrEquip
		}
		if strings.Contains(allBodies, "POS_FACEDOWN") && strings.Contains(allBodies, "Duel.Remove") {
			mask |= EffFaceDownBanish
		}
		if strings.Contains(allBodies, "AddCounter") || strings.Contains(allBodies, "CreateToken") {
			mask |= EffTokenOrCounter
		}
	}
	return mask
}

// CardLookup provides lock-free in-memory lookup of card metadata, RoleMask/Scores, and synergy weights.
type CardLookup struct {
	Cards            map[uint32]*carddb.CardRecord
	SynergyAdj       map[uint32]map[uint32]float64
	Protections      map[uint32]ProtectionMask
	MonsterEffectMap map[uint32]MonsterEffectMask
	BySetcode        map[uint16][]uint32 // setcode (exact and base 12-bit) -> Main Deck non-token card IDs
	Declarable       []protocol.DeclarableCard
	ReplayPriors     *ReplayPriors
	EvalWeights      *EvalWeights
	GBDTModel        *GBDTModel
	SearchConfig     *TunedSearchConfig
	CardOverrides    *CardOverrides
	ComboBook        *ComboBook
	ChokePoints      *ChokePointTable
}

func (l *CardLookup) Weights() *EvalWeights {
	if l != nil && l.EvalWeights != nil {
		return l.EvalWeights
	}
	return defaultEvalWeightsSingleton
}

func (l *CardLookup) Protection(code uint32) ProtectionMask {
	if l == nil || l.Protections == nil || code == 0 {
		return 0
	}
	return l.Protections[code]
}

func (l *CardLookup) MonsterEffects(code uint32) MonsterEffectMask {
	if l == nil || code == 0 {
		return 0
	}
	if l.MonsterEffectMap != nil {
		return l.MonsterEffectMap[code]
	}
	return CardMonsterEffects(l.Get(code))
}

// CardsBySetcode returns Main Deck non-token card IDs matching setcode (exact or base 12-bit).
func (l *CardLookup) CardsBySetcode(sc uint16) []uint32 {
	if l == nil || l.BySetcode == nil || sc == 0 {
		return nil
	}
	if ids := l.BySetcode[sc]; len(ids) > 0 {
		return ids
	}
	if base := sc & 0x0fff; base != 0 && base != sc {
		return l.BySetcode[base]
	}
	return nil
}

// ResolveDataAssetPath locates a sidecar JSON/DB data file (e.g. chokepoints.json, combo_book.json,
// deck_types.json) across the card_index.db directory, the executable's data/ directory, and ./data/.
func ResolveDataAssetPath(indexDir, filename string) string {
	var candidates []string
	if indexDir != "" {
		candidates = append(candidates, filepath.Join(indexDir, filename))
	}
	if exePath, err := os.Executable(); err == nil && exePath != "" {
		exeDir := filepath.Dir(exePath)
		candidates = append(candidates,
			filepath.Join(exeDir, "data", filename),
			filepath.Join(exeDir, filename),
		)
	}
	candidates = append(candidates, filepath.Join("data", filename))
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return p
		}
	}
	if indexDir != "" {
		return filepath.Join(indexDir, filename)
	}
	return filepath.Join("data", filename)
}

// LoadCardLookup loads card_index.db into memory for zero-allocation search scoring.
func LoadCardLookup(indexDBPath string) (*CardLookup, error) {
	return LoadCardLookupWithCDB(indexDBPath, "")
}

// LoadCardLookupWithCDB loads card_index.db and resolves card option strings and JSON tactical
// tables with fallback to fallbackCDBPath and sidecar <exeDir>/data/ directories.
func LoadCardLookupWithCDB(indexDBPath, fallbackCDBPath string) (*CardLookup, error) {
	db, err := carddb.OpenIndexDB(indexDBPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	cards, err := db.LoadAllCards()
	if err != nil {
		return nil, err
	}
	indexDir := filepath.Dir(indexDBPath)
	parentDir := filepath.Dir(indexDir)
	// Populate card string tables (str1..str16) from the first non-empty cards.cdb candidate
	// (guarding against 0-byte placeholder config/cards.cdb files when live CDB lives in expansions/).
	cdbCandidates := []string{
		filepath.Join(indexDir, "cards.cdb"),
		strings.TrimSpace(fallbackCDBPath),
		filepath.Join(parentDir, "expansions", "cards.cdb"),
		filepath.Join(parentDir, "cards.cdb"),
		ResolveDataAssetPath(indexDir, "cards.cdb"),
	}
	seenCDB := make(map[string]bool, len(cdbCandidates))
	for _, cdbCand := range cdbCandidates {
		if cdbCand == "" || seenCDB[cdbCand] {
			continue
		}
		seenCDB[cdbCand] = true
		if fi, stErr := os.Stat(cdbCand); stErr != nil || fi.IsDir() || fi.Size() == 0 {
			continue
		}
		if strs, serr := carddb.LoadCardStrings(cdbCand); serr == nil && len(strs) > 0 {
			for id, s := range strs {
				if cd := cards[id]; cd != nil {
					cd.Strings = s
				}
			}
			break
		}
	}
	adj, err := db.LoadSynergyAdj()
	if err != nil {
		return nil, err
	}
	decl := make([]protocol.DeclarableCard, 0, len(cards))
	for _, c := range cards {
		c.InitTextCache()
		decl = append(decl, protocol.DeclarableCard{
			Code:      c.ID,
			Alias:     c.Alias,
			Setcodes:  c.Setcodes,
			Type:      c.Type,
			Attribute: c.Attribute,
			Race:      c.Race,
		})
	}
	prots := make(map[uint32]ProtectionMask, len(cards))
	monEffs := make(map[uint32]MonsterEffectMask, len(cards))
	bySetcode := make(map[uint16][]uint32, 512)
	const nonMainMask = protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink | protocol.TypeToken
	for code, cd := range cards {
		if m := CardProtections(cd); m != 0 {
			prots[code] = m
		}
		if em := CardMonsterEffects(cd); em != 0 {
			monEffs[code] = em
		}
		if cd != nil && (cd.Type&nonMainMask) == 0 && len(cd.Setcodes) > 0 {
			addedSC := make(map[uint16]bool, len(cd.Setcodes)*2)
			for _, sc := range cd.Setcodes {
				if sc == 0 {
					continue
				}
				if !addedSC[sc] {
					addedSC[sc] = true
					bySetcode[sc] = append(bySetcode[sc], code)
				}
				if base := sc & 0x0fff; base != 0 && !addedSC[base] {
					addedSC[base] = true
					bySetcode[base] = append(bySetcode[base], code)
				}
			}
		}
	}
	for sc, list := range bySetcode {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
		bySetcode[sc] = list
	}
	priorsPath := ResolveDataAssetPath(indexDir, "replay_priors.json")
	weightsPath := ResolveDataAssetPath(indexDir, "eval_weights.json")
	gbdtPath := ResolveDataAssetPath(indexDir, "eval_gbdt.json")
	searchCfgPath := ResolveDataAssetPath(indexDir, "search_config.json")
	overridesPath := ResolveDataAssetPath(indexDir, "card_overrides.json")
	comboBookPath := ResolveDataAssetPath(indexDir, "combo_book.json")
	chokePointsPath := ResolveDataAssetPath(indexDir, "chokepoints.json")
	return &CardLookup{
		Cards:            cards,
		SynergyAdj:       adj,
		Protections:      prots,
		MonsterEffectMap: monEffs,
		BySetcode:        bySetcode,
		Declarable:       decl,
		ReplayPriors:     LoadReplayPriorsIfExists(priorsPath),
		EvalWeights:      LoadEvalWeightsIfExists(weightsPath),
		GBDTModel:        LoadGBDTModelIfExists(gbdtPath),
		SearchConfig:     LoadSearchConfigIfExists(searchCfgPath),
		CardOverrides:    LoadCardOverridesIfExists(overridesPath),
		ComboBook:        LoadComboBookIfExists(comboBookPath),
		ChokePoints:      LoadChokePointsIfExists(chokePointsPath),
	}, nil
}

func (l *CardLookup) Get(code uint32) *carddb.CardRecord {
	if l == nil || code == 0 {
		return nil
	}
	return l.Cards[code]
}

// HasNonTargetingRemoval reports whether any parsed Lua effect or card text removes cards without targeting.
func (l *CardLookup) HasNonTargetingRemoval(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.NonDestructionRemoval && !ef.TargetsCard {
			return true
		}
	}
	eff := l.MonsterEffects(code)
	if eff.Has(EffTributeOppRemove) {
		return true
	}
	if eff.Has(EffNonDestructRemoval) && !strings.Contains(cd.LowerDesc(), "target ") {
		return true
	}
	return false
}

// HasNonDestructionRemoval reports whether any parsed Lua effect or card text removes cards without destroying them.
func (l *CardLookup) HasNonDestructionRemoval(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.NonDestructionRemoval {
			return true
		}
	}
	return l.MonsterEffects(code).Has(EffNonDestructRemoval | EffTributeOppRemove | EffControlSteal)
}

// HasEffectCost reports whether any parsed Lua effect on code declares an explicit activation cost.
func (l *CardLookup) HasEffectCost(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.HasCost {
			return true
		}
	}
	return false
}

// IsHardOncePerTurn reports whether code has at least one HOPT/OPD restriction in its Lua script.
func (l *CardLookup) IsHardOncePerTurn(code uint32) bool {
	cd := l.Get(code)
	if cd == nil {
		return false
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.IsHOPT {
			return true
		}
	}
	return false
}

// SummonLockKind returns the strongest summon-lock category extracted from code's Lua script (or "").
func (l *CardLookup) SummonLockKind(code uint32) string {
	cd := l.Get(code)
	if cd == nil {
		return ""
	}
	for _, ef := range cd.Analysis.Effects {
		if ef.SummonLockType != "" {
			return ef.SummonLockType
		}
	}
	return ""
}

// ScoreBoard evaluates a visible board state from perspective (0 or 1).
// Higher is better for perspective; terminal wins/losses return +/- 10000.
func ScoreBoard(st *state.BoardState, perspective uint8, lookup *CardLookup) float64 {
	blend := 0.0
	if lookup != nil && lookup.SearchConfig != nil && lookup.SearchConfig.GBDTBlend != nil {
		blend = *lookup.SearchConfig.GBDTBlend
	}
	return ScoreBoardWithWeightsAndBelief(st, perspective, lookup, lookup.Weights(), nil, blend)
}

// ScoreBoardLinear evaluates a board state using strictly the 29-weight linear evaluator (no GBDT).
func ScoreBoardLinear(st *state.BoardState, perspective uint8, lookup *CardLookup) float64 {
	return ScoreBoardWithWeights(st, perspective, lookup, lookup.Weights())
}

func isFaceUpFieldCard(c *state.CardInstance) bool {
	if c == nil {
		return false
	}
	if (c.Position & protocol.PosFaceDown) != 0 {
		return false
	}
	return (c.Position&protocol.PosFaceUp) != 0 || c.Public
}

func isOnFieldCardDisabled(st *state.BoardState, con, loc uint8, seq uint32) bool {
	if st == nil {
		return false
	}
	p := con & 0x1
	switch uint32(loc) {
	case protocol.LocationMZone:
		if int(seq) < len(st.Players[p].MZone) {
			c := st.Players[p].MZone[seq]
			return c != nil && (c.Status&protocol.StatusDisabled) != 0
		}
	case protocol.LocationSZone:
		if int(seq) < len(st.Players[p].SZone) {
			c := st.Players[p].SZone[seq]
			return c != nil && (c.Status&protocol.StatusDisabled) != 0
		}
	}
	return false
}

func idleHasSummonableCode(summonable []protocol.IdleCard, code uint32) bool {
	if code == 0 {
		return false
	}
	for _, c := range summonable {
		if c.Code == code {
			return true
		}
	}
	return false
}

func isLiveNegateBoss(m *state.CardInstance, st *state.BoardState, lookup *CardLookup) bool {
	if m == nil || !isFaceUpFieldCard(m) || (m.Status&protocol.StatusDisabled) != 0 || lookup == nil {
		return false
	}
	cd := lookup.Get(m.Code)
	if cd == nil {
		return false
	}
	if (cd.Type&protocol.TypeXyz) != 0 && m.OverlayCount == 0 {
		return false
	}
	if st != nil && st.ActivatedThisTurn[m.Code] > 0 {
		return false
	}
	if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
		cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate) {
		return true
	}
	return lookup.MonsterEffects(m.Code).Has(EffNegateMonster | EffNegateSpellTrap)
}

func countLiveNegateBosses(st *state.BoardState, me uint8, lookup *CardLookup) int {
	if st == nil || lookup == nil {
		return 0
	}
	cnt := 0
	for _, m := range st.Players[me&0x1].MZone {
		if isLiveNegateBoss(m, st, lookup) {
			cnt++
		}
	}
	return cnt
}

func hasActiveBoard(ps *state.PlayerState) bool {
	if ps == nil {
		return false
	}
	for _, m := range ps.MZone {
		if m != nil {
			return true
		}
	}
	for _, s := range ps.SZone {
		if s != nil {
			return true
		}
	}
	return false
}

func isStrandedFieldHandTrap(cd *carddb.CardRecord) bool {
	if cd == nil || cd.ATK > 1200 {
		return false
	}
	if !cd.RoleMask.Has(carddb.RoleHandTrap) && cd.Scores[carddb.IdxHandTrap] < 0.5 {
		return false
	}
	return !cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleBossPayoff) &&
		cd.Scores[carddb.IdxStarter] < 0.5 &&
		cd.Scores[carddb.IdxExtender] < 0.5 &&
		cd.Scores[carddb.IdxBossPayoff] < 0.5
}

func countDisruptionBuckets(ps *state.PlayerState, lookup *CardLookup) int {
	if ps == nil {
		return 0
	}
	var omni, negate, quick, backrow, handtrap bool
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if cd == nil || isStrandedFieldHandTrap(cd) {
			continue
		}
		if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleOmniNegate) {
			omni = true
		}
		if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleNegate) {
			negate = true
		}
		if cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.RoleMask.Has(carddb.RoleQuickDisruption) {
			quick = true
		}
	}
	for _, s := range ps.SZone {
		if s == nil {
			continue
		}
		cd := lookup.Get(s.Code)
		if cd == nil {
			continue
		}
		if (s.Position & protocol.PosFaceUp) != 0 {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleOmniNegate) {
				omni = true
			}
			if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.RoleMask.Has(carddb.RoleNegate) {
				negate = true
			}
			if cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.RoleMask.Has(carddb.RoleQuickDisruption) {
				quick = true
			}
		} else if cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
			cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) ||
			cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
			backrow = true
		}
	}
	for _, h := range ps.Hand {
		if cd := lookup.Get(h.Code); cd != nil && (cd.Scores[carddb.IdxHandTrap] >= 0.5 || cd.RoleMask.Has(carddb.RoleHandTrap)) {
			handtrap = true
			break
		}
	}
	count := 0
	for _, ok := range []bool{omni, negate, quick, backrow, handtrap} {
		if ok {
			count++
		}
	}
	return count
}

func hasLiveMonsterNegate(ps *state.PlayerState, lookup *CardLookup) bool {
	if ps == nil {
		return false
	}
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if isStrandedFieldHandTrap(cd) {
			continue
		}
		if lookup.MonsterEffects(m.Code).Has(EffNegateMonster) {
			return true
		}
		if cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) {
				return true
			}
		}
	}
	return false
}

// Nibiru activates in the hand. A targeted field negate or a spell/trap-only
// counter does not protect a fifth summon. Prefer the parsed chain effect when
// available; older indexes and text-only cards still have role scores.
func canAnswerNibiru(cd *carddb.CardRecord, ps *state.PlayerState, lookup *CardLookup) bool {
	if cd == nil || isSpellTrapOnlyNegate(cd) || isAttributeGYGatedNegate(cd, ps, lookup) {
		return false
	}
	if cd.Analysis.Flags.Has(carddb.IRActivated) {
		for i := range cd.Analysis.Effects {
			ef := &cd.Analysis.Effects[i]
			if ef.Flags.Has(carddb.IRMonsterNegate) && ef.Locations&protocol.LocationMZone != 0 && ef.LPCost < ps.LP {
				return true
			}
		}
		return false
	}
	return cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.Scores[carddb.IdxOmniNegate] >= .5 || lookup.MonsterEffects(cd.ID).Has(EffNegateMonster)
}

func needsFifthSummonNegate(st *state.BoardState, me uint8, lookup *CardLookup, belief *BeliefTracker) bool {
	if st == nil || st.TurnPlayer != me || st.SelfSummonsThisTurn != 4 ||
		(st.Phase != protocol.PhaseMain1 && st.Phase != protocol.PhaseMain2) || belief.Prob(BeliefTagNibiru) < .14 {
		return false
	}
	ps := &st.Players[me]
	for _, m := range ps.MZone {
		if isLiveNegateBoss(m, st, lookup) && canAnswerNibiru(lookup.Get(m.Code), ps, lookup) {
			return false
		}
	}
	return true
}

func countLiveInterruptions(ps *state.PlayerState, lookup *CardLookup) int {
	if ps == nil {
		return 0
	}
	count := 0
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if isStrandedFieldHandTrap(cd) {
			continue
		}
		if lookup.Protection(m.Code).Has(ProtActivationLock) ||
			lookup.MonsterEffects(m.Code).Has(EffSummonLock|EffMacroRedirect|EffNegateMonster|EffNegateSpellTrap|EffGYDisruption) {
			count++
			continue
		}
		if cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
				cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				count++
			}
		}
	}
	for _, s := range ps.SZone {
		if s == nil {
			continue
		}
		if cd := lookup.Get(s.Code); cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
				cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleNegate) ||
				cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
				count++
			}
		}
	}
	return count
}

// ScorePromptAction assigns a deck-agnostic tactical heuristic prior to one legal response.
func ScorePromptAction(p protocol.Prompt, resp []byte, st *state.BoardState, lookup *CardLookup) float64 {
	return scorePromptAction(p, resp, st, lookup, nil)
}

func scorePromptAction(p protocol.Prompt, resp []byte, st *state.BoardState, lookup *CardLookup, belief *BeliefTracker) (score float64) {
	me := p.Player() & 0x1
	opp := 1 - me

	var myMonsters, myAttackMonsters, oppMonsters int
	var maxMyATK, totalDirectATK, minOppATK, maxOppATK int32
	if st != nil {
		minOppATK = 1 << 30
		for seq, m := range st.Players[me].MZone {
			if m == nil {
				continue
			}
			myMonsters++
			atk := effectiveAttackStat(m, lookup)
			if (m.Position&protocol.PosFaceUpAttack) != 0 && !wasAttackedThisTurn(st, me, uint32(seq)) {
				myAttackMonsters++
				if atk > maxMyATK {
					maxMyATK = atk
				}
				if atk > 0 && !lookup.Protection(m.Code).Has(ProtOpponentNoBattleDamage) {
					totalDirectATK += atk
				}
			} else if myAttackMonsters == 0 && atk > maxMyATK {
				maxMyATK = atk
			}
		}
		for _, m := range st.Players[opp].MZone {
			if m == nil {
				continue
			}
			oppMonsters++
			atk := effectiveATK(m, lookup)
			if (m.Position & protocol.PosFaceUpAttack) != 0 {
				if atk > maxOppATK {
					maxOppATK = atk
				}
				if atk < minOppATK {
					minOppATK = atk
				}
			} else if (m.Position & protocol.PosFaceUpDefense) != 0 {
				def := effectiveDEF(m, lookup)
				if def < minOppATK {
					minOppATK = def
				}
			} else {
				// Face-down defense unknown; treat as ~1200 DEF
				if 1200 < minOppATK {
					minOppATK = 1200
				}
			}
		}
		if oppMonsters == 0 {
			minOppATK = 0
		}
	}

	switch pr := p.(type) {
	case *protocol.SelectIdleCmdPrompt:
		if len(resp) < 4 {
			return 0
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		alreadyLethal := pr.CanBP && hasClearBoardLethal(st, me, lookup)
		oppStyle := DetectOpponentPlaystyle(st, me, lookup)
		capIfLethal := func(sc float64) float64 {
			if alreadyLethal && sc > 13.5 {
				return 13.5 // Never link away or over-extend past guaranteed lethal (To BP = 18.0)
			}
			return sc
		}
		switch cmdType {
		case 0: // Normal Summon
			if idx < len(pr.Summonable) {
				if sc, ok := controlSummon(pr.Summonable[idx].Code, st, me); ok {
					return capIfLethal(sc)
				}
				cd := lookup.Get(pr.Summonable[idx].Code)
				sc := 6.0
				if cd != nil {
					sc += cd.Scores[carddb.IdxStarter]*4.0 + cd.Scores[carddb.IdxExtender]*2.0 + float64(cd.ATK)/1000.0
					if cd.Analysis.Flags.Has(carddb.IRNormalTrigger) && (st == nil || st.ActivatedThisTurn[cd.ID] == 0) {
						sc += 1.5
					}
					// Never waste a pure hand trap (e.g. Mulcharmy Purulia, Ash, Veiler) on a pointless Normal Summon.
					isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
					if isPureHT && cd.ATK <= 1000 {
						inMP2 := st != nil && st.Phase == protocol.PhaseMain2
						canSynchroFollowUp := (cd.Type&protocol.TypeTuner) != 0 && myMonsters > 0 && !inMP2
						if inMP2 || (!canSynchroFollowUp && len(pr.SpSummonable) == 0) {
							sc -= 7.0 // strictly below To End Phase (1.2)
						} else {
							sc -= 4.5
						}
					} else if isPureHT && (cd.Level&0xff) >= 5 && myMonsters > 0 {
						// Never Tribute Summon a high-Level hand trap (e.g. Nibiru) over an established board.
						sc -= 12.5
					} else if lv := cd.Level & 0xff; lv >= 5 && myMonsters > 0 {
						// In modern Yu-Gi-Oh!, Tribute Summoning a Level 5+ monster over our own board
						// is usually a severe -1/-2 blunder unless it's a Tribute-Summon payoff or clears lethal.
						lowDesc := cd.LowerDesc()
						isTributePayoff := strings.Contains(lowDesc, "tribute summon") &&
							(strings.Contains(lowDesc, "if this card is tribute summoned") ||
								strings.Contains(lowDesc, "when this card is tribute summoned") ||
								strings.Contains(lowDesc, "while this tribute summoned"))
						unlocksLethal := !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 && wouldUnlockLethalBySummon(st, me, cd.ATK, lookup)
						clearsOppInBP := pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 && len(pr.SpSummonable) == 0 && oppMonsters > 0 && cd.ATK >= maxMyATK+1000 && cd.ATK >= minOppATK
						if !isTributePayoff && !unlocksLethal && !clearsOppInBP {
							if lv >= 7 {
								sc -= 10.5
							} else {
								sc -= 8.5
							}
						}
					}
					if hasOpponentDisruption(st, me, lookup) && cd.Scores[carddb.IdxStarter] >= 0.55 {
						// Preserve the Normal Summon until expendable effects have drawn negates.
						sc -= 1.5
					}
					if !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 && wouldUnlockLethalBySummon(st, me, cd.ATK, lookup) {
						sc += 4.0 // Normal Summon completes exact lethal
					}
					if lookup.MonsterEffects(cd.ID).Has(EffFlipEffect) && cd.ATK <= 1600 && !alreadyLethal {
						// Prefer Setting low-ATK Flip monsters face-down rather than Normal Summoning them face-up.
						sc -= 2.5
					}
				}
				if oppStyle == PlaystyleBurn && myMonsters >= 2 && !alreadyLethal {
					// Avoid over-committing extra bodies into Just Desserts / Secret Barrel / Lava Golem.
					sc -= 2.0
				}
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.Summonable[idx].Code, turn)
				}
				return capIfLethal(sc)
			}
		case 1: // Special Summon (Extra Deck / inherent SS)
			if idx < len(pr.SpSummonable) {
				cd := lookup.Get(pr.SpSummonable[idx].Code)
				sc := 8.5
				if cd != nil {
					link := cd.Type&protocol.TypeLink != 0 && uint32(pr.SpSummonable[idx].Location) == protocol.LocationExtra
					unlocksLethal := false
					if link {
						sc += malissPayoff(cd, st, me, lookup)
					}
					if !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 {
						if link {
							plan := projectLink(st, me, cd, lookup)
							unlocksLethal = plan.lethal
							if plan.delay {
								sc -= 5
								if oppMonsters == 0 && countSZone(st.Players[opp]) == 0 {
									sc -= 12
								}
							}
						} else {
							unlocksLethal = wouldUnlockLethalBySummon(st, me, cd.ATK, lookup)
						}
					}
					// An alternate procedure like TY-PHON ends our summon sequence.
					if cd.Analysis.Flags.Has(carddb.IRBlockNormal) && cd.Analysis.Flags.Has(carddb.IRBlockSpecial) &&
						uint32(pr.SpSummonable[idx].Location) == protocol.LocationExtra {
						if myMonsters > 0 && oppMonsters == 0 {
							return -2
						}
						if len(pr.Summonable)+len(pr.SpSummonable)+len(pr.Activatables) > 1 {
							return 4
						}
					}
					// Extra Deck summons are often the point where a generic Cyberse,
					// Branded, or Synchro line turns its material into interaction. Keep
					// plain negates and quick disruptions visible to the prior instead of
					// rewarding only omni-negates and large bodies.
					omniPrior := cd.Scores[carddb.IdxOmniNegate]
					if omniPrior > 0 && isSpellTrapOnlyNegate(cd) {
						omniPrior = 0
					}
					sc += cd.Scores[carddb.IdxBossPayoff]*4.5 +
						omniPrior*4.0 +
						cd.Scores[carddb.IdxNegate]*2.0 +
						cd.Scores[carddb.IdxQuickDisruption]*2.0 +
						cd.Scores[carddb.IdxFloodgate]*2.0 +
						cd.Scores[carddb.IdxExtender]*2.5 + float64(cd.ATK)/900.0
					if st == nil || st.ActivatedThisTurn[cd.ID] == 0 {
						sc += cd.Scores[carddb.IdxStarter]*2.8 + cd.Scores[carddb.IdxDrawPower]*2.2
					}
					if !alreadyLethal && uint32(pr.SpSummonable[idx].Location) == protocol.LocationExtra &&
						needsFifthSummonNegate(st, me, lookup, belief) && canAnswerNibiru(cd, &st.Players[me], lookup) {
						sc += 3.5
					}
					prot := lookup.Protection(cd.ID)
					eff := lookup.MonsterEffects(cd.ID)
					if (eff.Has(EffSearchTutor|EffSummonSpell) || cd.Analysis.Flags.Has(carddb.IRSpecialTrigger)) && (st == nil || st.ActivatedThisTurn[cd.ID] == 0) {
						sc += 1.8
					}
					hasT1Protection := prot.Has(ProtUntargetable | ProtEffectIndestructible | ProtUnaffected | ProtActivationLock | ProtBoardDestroyShield)
					hasT1EffectPayoff := eff.Has(EffSummonLock | EffMacroRedirect | EffNegateSpellTrap | EffNegateMonster | EffGYDisruption | EffSelfDodgeTagOut | EffFaceDownBanish | EffHandRip)
					if hasT1EffectPayoff {
						sc += 1.5
					}
					if (hasT1Protection || eff.Has(EffSummonLock|EffMacroRedirect|EffNegateSpellTrap|EffNegateMonster)) && (st == nil || st.Turn == 1 || st.Phase == protocol.PhaseMain2) {
						// Prioritize summoning protected, lock, macro-redirect, negate, or destruction-shielding end-board bosses.
						sc += 2.2
					}
					if isBoardBreaker(cd) && hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
						sc += 6.0
					}
					// Going 2nd / breaking boards: prioritize counter-removal bosses against opponent's protected threats.
					if st != nil && oppMonsters > 0 {
						oppHasUnaffectedOrUntarget := false
						oppHasIndesOrFloater := false
						for _, om := range st.Players[opp].MZone {
							if om == nil || !isFaceUpFieldCard(om) {
								continue
							}
							op := lookup.Protection(om.Code)
							if op.Has(ProtUnaffected | ProtUntargetable) {
								oppHasUnaffectedOrUntarget = true
							}
							if op.Has(ProtEffectIndestructible | ProtGYFloater) {
								oppHasIndesOrFloater = true
							}
						}
						if eff.Has(EffTributeOppRemove) {
							if oppHasUnaffectedOrUntarget {
								sc += 4.2
							} else {
								sc += 2.4
							}
						}
						if oppHasIndesOrFloater && eff.Has(EffNonDestructRemoval) {
							sc += 2.2
						}
						if eff.Has(EffSTZonePlaceOrEquip | EffFaceDownBanish) {
							sc += 2.2
						}
						if eff.Has(EffControlSteal) {
							sc += 2.2
						}
						if eff.Has(EffFlipOrStatDebuff) {
							sc += 1.5
						}
						if eff.Has(EffChainLock) && hasOpponentDisruption(st, me, lookup) {
							sc += 2.0
						}
						if pr.CanBP && st.Phase == protocol.PhaseMain1 && eff.Has(EffBattleTrickOrLock) {
							sc += 1.6
						}
					}
					// Burn/tax closer when opponent is in lethal effect-damage range.
					if st != nil && st.Turn >= 2 && st.Players[opp].LP > 0 && st.Players[opp].LP <= 2000 && eff.Has(EffBurnOrTax) {
						sc += 4.0
					}
					// On Turn 1 Going 1st, avoid burning 2+ engine bodies on a Going-2nd Extra Deck beatstick
					// (e.g. Hraesvelgr / Borrelsword) that adds zero Turn-1 disruption, protection, or combo extension.
					if st != nil && st.Turn == 1 && st.TurnPlayer == me && myMonsters >= 2 {
						isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
						hasT1Disrupt := cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
							cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
							cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate|carddb.RoleQuickDisruption|carddb.RoleFloodgate)
						hasCombo := cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5 ||
							cd.Scores[carddb.IdxDrawPower] >= 0.5 || cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower)
						if isExtra && !hasT1Disrupt && !hasT1Protection && !hasT1EffectPayoff && !hasCombo {
							sc -= 6.5
						}
					}
					// On Turn 2+ Main Phase 1 when pushing for OTK, prioritize high-ATK / multi-attack closers.
					if !alreadyLethal && pr.CanBP && st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 {
						if isOTKCloser(cd) {
							sc += 3.0
						}
						if unlocksLethal {
							sc += 3.5
						}
					}
					// Post-Battle Main Phase 2 consolidation: reward overlaying AA-ZEUS, summoning TY-PHON
					// into a surviving board, or consolidating spent attackers into S:P Little Knight / I:P Masquerena.
					if st != nil && st.Phase == protocol.PhaseMain2 {
						switch cd.ID {
						case 90448279, 90448280, 90448282: // Divine Arsenal AA-ZEUS - Sky Thunder
							sc += 5.5
						case 93039339, 93039340: // Super Starslayer TY-PHON - Sky Crisis
							if oppMonsters > 0 {
								sc += 3.8
							}
						case 29301450, 29301451, 65741786, 65741787, 65741789: // S:P Little Knight / I:P Masquerena
							sc += 2.6
						}
					}
					// Maxx "C" / Mulcharmy compromise board (G-uke): once an interruption board is established
					// on Turn 1 or Main Phase 2 (no lethal window this turn), avoid feeding extra draws on non-boss climbs.
					if st != nil && st.LingeringDrawActive[opp] > 0 && !alreadyLethal &&
						(st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
						myMonsters >= 1 && hasEstablishedEndBoard(st, me, lookup) {
						isHighImpactStopBoss := cd.Scores[carddb.IdxOmniNegate] >= 0.6 || cd.Scores[carddb.IdxFloodgate] >= 0.6 ||
							cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleFloodgate)
						if !isHighImpactStopBoss {
							sc -= 4.5
						}
					}
					// Prevent senseless Link-1 -> Link-1 self-cannibalization (e.g. linking Shizuku away on Turn 1
					// into Kagari with 0 Spells in GY, or into a Battle-Phase-only Link-1 like Hayate on Turn 1).
					if st != nil && (cd.Type&protocol.TypeLink) != 0 && (cd.Level&0xff) == 1 && myMonsters == 1 {
						lowDesc := cd.LowerDesc()
						// Check if candidate's on-summon payoff requires a Spell/Trap in GY that doesn't exist yet.
						if (strings.Contains(lowDesc, "spell in your gy") || strings.Contains(lowDesc, "spell card in your gy")) &&
							!hasSpellInGY(st.Players[me], lookup) {
							sc -= 7.5
						}
						// Check if candidate's main utility is attacking directly / battle-phase trigger when no BP exists.
						if (st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
							(strings.Contains(lowDesc, "can attack directly") || strings.Contains(lowDesc, "if this card battled")) &&
							!strings.Contains(lowDesc, "during the end phase") && !hasT1Protection {
							sc -= 7.5
						}
						// If our sole monster is already a Link-1 with an End Phase / disruption / search payoff,
						// discourage sidegrading it into another Link-1 on Turn 1 or Main Phase 2.
						// Similarly, in Main Phase 1 with Battle Phase open, never link away an unattacked
						// direct-attacking Link-1 (e.g. Sky Striker Ace - Hayate) before it attacks!
						for seq, m := range st.Players[me].MZone {
							if m != nil && isFaceUpFieldCard(m) {
								if mcd := lookup.Get(m.Code); mcd != nil && (mcd.Type&protocol.TypeLink) != 0 && (mcd.Level&0xff) == 1 {
									mDesc := mcd.LowerDesc()
									if st.Turn == 1 || st.Phase == protocol.PhaseMain2 {
										if strings.Contains(mDesc, "during the end phase") ||
											mcd.Scores[carddb.IdxNegate] >= 0.5 || mcd.Scores[carddb.IdxQuickDisruption] >= 0.5 {
											sc -= 8.0
										}
									} else if pr.CanBP && st.Phase == protocol.PhaseMain1 && !wasAttackedThisTurn(st, me, uint32(seq)) &&
										(strings.Contains(mDesc, "can attack directly") || strings.Contains(mDesc, "if this card battled")) {
										sc -= 8.0
									}
								}
								break
							}
						}
					}
					// Preserve live negate / omni-negate bosses (e.g. Number 90: Photon Lord, Baronne):
					// avoid linking them away into a non-negate Link-1/Link-2 (e.g. S:P Little Knight)
					// unless it unlocks lethal or clears a protected opponent threat.
					if st != nil && (cd.Type&protocol.TypeLink) != 0 {
						linkRating := int(cd.Level & 0xff)
						if linkRating >= 1 && linkRating <= 3 {
							liveNegates := countLiveNegateBosses(st, me, lookup)
							candIsNegate := cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
								cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate) ||
								eff.Has(EffNegateMonster|EffNegateSpellTrap)
							if liveNegates > 0 && myMonsters-liveNegates < linkRating && !candIsNegate && !unlocksLethal && !isOTKCloser(cd) {
								sc -= 6.0
							}
						}
					}
					hasHoldableQuickBoss := cd.RoleMask.Has(carddb.RoleQuickDisruption|carddb.RoleOmniNegate|carddb.RoleNegate|carddb.RoleFloodgate) ||
						cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
						cd.Scores[carddb.IdxNegate] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5
					if !hasHoldableQuickBoss {
						sc -= selfHarmActivationPenalty(cd, st, me, lookup)
					}
				}
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.SpSummonable[idx].Code, turn)
				}
				return capIfLethal(sc)
			}
		case 2: // Reposition
			if idx < len(pr.Reposable) {
				rc := pr.Reposable[idx]
				cd := lookup.Get(rc.Code)
				var curPos uint32
				var atk, def int32
				if st != nil && int(rc.Sequence) < 7 && st.Players[me].MZone[rc.Sequence] != nil {
					m := st.Players[me].MZone[rc.Sequence]
					curPos = m.Position
					atk = effectiveATK(m, lookup)
					def = effectiveDEF(m, lookup)
				} else if cd != nil {
					atk, def = cd.ATK, cd.DEF
				}
				inMP1 := st == nil || st.Phase == protocol.PhaseMain1
				inMP2 := st != nil && st.Phase == protocol.PhaseMain2
				// Flip Summon a face-down Flip-effect monster in Main Phase 1 to trigger its FLIP effect!
				if (curPos&protocol.PosFaceDown) != 0 && inMP1 && lookup.MonsterEffects(rc.Code).Has(EffFlipEffect) {
					return capIfLethal(6.5)
				}
				if (curPos & protocol.PosDefense) != 0 { // Defense -> Attack
					if inMP1 && pr.CanBP && (st == nil || st.Turn >= 2) {
						if !alreadyLethal && wouldUnlockLethalByAttack(st, me, int(rc.Sequence), lookup) {
							return 19.0 // Flip Defense monster to Attack to unlock immediate lethal
						}
						if atk >= 1000 && (oppMonsters == 0 || atk >= minOppATK) {
							return capIfLethal(4.5 + math.Min(float64(atk), 4000.0)/1500.0)
						}
					}
					return 0.5
				}
				if (curPos & protocol.PosFaceUpAttack) != 0 { // Attack -> Defense
					prot := lookup.Protection(rc.Code)
					wipeImmune := prot.Has(ProtUnaffected) || prot.Has(ProtEffectIndestructible)
					if inMP2 && !wipeImmune && (def >= 1200 || (def >= atk+500 && atk <= 1800)) {
						return 3.8 // Shift non-immune monster to Defense in MP2 to dodge Lightning Storm
					}
					if inMP1 && !alreadyLethal && def >= atk+800 && oppMonsters > 0 && atk < minOppATK {
						return 2.4
					}
					return 0.3
				}
				if cd != nil && atk >= 1500 && inMP1 {
					return capIfLethal(3.5)
				}
				return 0.8
			}
		case 3: // Monster Set
			if idx < len(pr.MSetable) {
				cd := lookup.Get(pr.MSetable[idx].Code)
				sc := 2.0
				if cd != nil {
					if (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter) {
						return -1.5 // Keep hand traps in hand rather than setting them face-down
					}
					if (cd.Level&0xff) >= 5 && myMonsters > 0 {
						return -6.5 // Never Tribute Set a Level 5+ monster over our own monsters
					}
					if lookup.MonsterEffects(cd.ID).Has(EffFlipEffect) {
						sc = 6.2 + cd.Scores[carddb.IdxStarter]*1.5 // Intentionally Set Flip-effect monsters face-down
					} else if cd.DEF < 1500 &&
						(cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) || cd.Scores[carddb.IdxStarter] >= 0.45 || cd.Scores[carddb.IdxExtender] >= 0.45) &&
						idleHasSummonableCode(pr.Summonable, cd.ID) {
						// Never Set a fragile non-Flip Starter/Extender (e.g. White Rabbit 1200/300) face-down
						// when Normal Summoning it face-up is legal.
						return -4.0
					} else if cd.DEF > cd.ATK && cd.DEF >= 1500 {
						sc = 3.5
					}
				}
				return sc
			}
		case 4: // Spell/Trap Set
			if idx < len(pr.SSetable) {
				code := pr.SSetable[idx].Code
				cd := lookup.Get(code)
				sc := 2.5
				mySZone := 0
				dupSet := 0
				if st != nil {
					for _, s := range st.Players[me].SZone {
						if s != nil {
							mySZone++
							if s.Code == code && (s.Position&protocol.PosFaceUp) == 0 {
								dupSet++
							}
						}
					}
				}
				if cd != nil {
					eff := lookup.MonsterEffects(code)
					if oppStyle == PlaystyleBurn && mySZone >= 1 && !eff.Has(EffCounterNegate) && cd.Scores[carddb.IdxNegate] < 0.5 && !eff.Has(EffBackrowRemoval) {
						// Avoid clogging backrow with non-negate S/T against Chain Burn (Secret Barrel / Chain Strike).
						sc -= 2.2
					}
					if (cd.Type & protocol.TypeTrap) != 0 {
						sc = 5.5 + cd.Scores[carddb.IdxNegate]*2.5 + cd.Scores[carddb.IdxQuickDisruption]*2.0 + cd.Scores[carddb.IdxFloodgate]*2.5
						if eff.Has(EffCounterNegate) {
							sc += 2.0
						}
						if eff.Has(EffFloodgateST | EffSummonLock | EffMacroRedirect) {
							sc += 1.6
						}
						if eff.Has(EffBoardProtectST) {
							sc += 1.5
						}
						if eff.Has(EffBattleST) {
							sc += 1.2
						}
					} else if (cd.Type & protocol.TypeQuickPlay) != 0 {
						isQPDisrupt := cd.RoleMask.Has(carddb.RoleQuickDisruption|carddb.RoleNegate|carddb.RoleOmniNegate) ||
							cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
							eff.Has(EffGYDisruption|EffBackrowRemoval|EffFlipOrStatDebuff|EffBoardProtectST|EffBattleST|EffNonDestructRemoval) ||
							(eff.Has(EffSummonSpell) && eff.Has(EffChainLock|EffTributeOppRemove))
						isQPStarter := cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower) ||
							cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5
						if isQPStarter && !isQPDisrupt {
							// Keep Quick-Play starters (e.g. Purrely Memories) in hand instead of clogging backrow.
							sc = 0.8
						} else {
							sc = 4.2 + cd.Scores[carddb.IdxQuickDisruption]*2.0
							if isQPDisrupt {
								sc += 1.4
							}
						}
					} else {
						// Avoid setting Normal Spells unnecessarily
						sc = 0.2
					}
					// Never lock out the 5th S/T zone unless setting a critical floodgate, counter negate, or wipe shield.
					if mySZone >= 4 && !cd.RoleMask.Has(carddb.RoleFloodgate|carddb.RoleOmniNegate) &&
						!eff.Has(EffCounterNegate|EffBoardProtectST|EffFloodgateST) {
						return 0.4
					}
					if dupSet == 1 {
						sc -= 2.5
					} else if dupSet >= 2 {
						sc -= 6.5 // Never set a 3rd copy of the same Trap (e.g. 3x Imperm)
					}
				}
				// Defer setting backrow in MP1 until after live combo starters/summons are executed.
				if st != nil && setBackrow(&st.Players[me]) == 0 && setBackrow(&st.Players[opp]) > 0 {
					for _, c := range pr.Summonable {
						if c.Code == denkoSekka {
							return 0.1
						}
					}
				}
				if (st == nil || st.Phase == protocol.PhaseMain1) && hasLiveMainPhaseCombo(pr, lookup) {
					sc -= 3.5
				}
				// Main Phase 2 Set Discipline: on Turn 2+ in MP1 when Battle Phase is available and we have
				// viable attackers, hold reactive Traps / Quick-Play Spells in hand until Main Phase 2 so
				// newly set backrow isn't sniped in BP and doesn't telegraph or block Evenly Matched / bluff lines.
				if st != nil && st.Turn >= 2 && st.Phase == protocol.PhaseMain1 && pr.CanBP &&
					myMonsters > 0 && (oppMonsters == 0 || maxMyATK >= minOppATK || hasLiveReflectAttacker(st, me, opp, lookup)) &&
					len(st.Players[me].Hand) <= 6 && !handContainsCardCode(st.Players[me].Hand, cardOfDemise) {
					if sc > 3.6 {
						sc = 3.6 - 0.1*float64(dupSet)
					}
				}
				// Under opponent's Maxx "C" / Mulcharmy on Turn 1 or MP2, setting disruptive Traps/Quick-Plays
				// adds 0 opponent draws and fortifies the compromise board before passing turn.
				if st != nil && st.LingeringDrawActive[opp] > 0 &&
					(st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
					cd != nil && ((cd.Type&protocol.TypeTrap) != 0 || (cd.Type&protocol.TypeQuickPlay) != 0) &&
					dupSet == 0 && mySZone < 4 && sc >= 4.0 {
					sc += 2.8
				}
				return capIfLethal(sc)
			}
		case 5: // Activate
			if idx < len(pr.Activatables) {
				act := pr.Activatables[idx]
				cd := lookup.Get(act.Code)
				ir := cd.EffectFor(act.Desc, act.Location)
				if unsafeActivation(ir, st, me, oppMonsters) {
					return -12
				}
				if ir.LPCost > 0 {
					defer func() { score -= activationRisk(ir, st, me, lookup) }()
				}
				if sc, ok := controlActivation(pr.Activatables[idx], pr, st, me, lookup); ok {
					return capIfLethal(sc)
				}
				if isOnFieldCardDisabled(st, me, pr.Activatables[idx].Location, pr.Activatables[idx].Sequence) {
					// Never repeatedly activate a negated on-field card's ignition effect (e.g. Impermed
					// Accesscode Talker banishing its own GY + itself 5 times while negated).
					return -12.0
				}
				sc := 6.5
				if lookup != nil && lookup.ReplayPriors != nil {
					turn := 1
					if st != nil && st.Turn > 0 {
						turn = st.Turn
					}
					sc += lookup.ReplayPriors.OpenerPriorBonus(pr.Activatables[idx].Code, turn)
				}
				if cd != nil {
					// Never activate pure opponent-turn hand traps (e.g. Mulcharmy Fuwalos/Purulia, Maxx "C")
					// during our own Main Phase — hold them in hand for the opponent's turn.
					isPureOwnTurnHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) &&
						!cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) &&
						cd.Scores[carddb.IdxStarter] < 0.5 && cd.Scores[carddb.IdxExtender] < 0.5
					if isPureOwnTurnHT && (st == nil || st.TurnPlayer == me) {
						return -4.0
					}
					// Guard against self-destructive Field Spell overwrites from hand (e.g. activating a 2nd copy
					// of Yummyusment☆Mignon over an already face-up Mignon, or overwriting a freshly placed
					// Field Spell with another Field Spell that has no on-activation effect).
					if st != nil && uint32(pr.Activatables[idx].Location) == protocol.LocationHand && (cd.Type&protocol.TypeField) != 0 {
						if existing := st.Players[me].SZone[5]; existing != nil && isFaceUpFieldCard(existing) {
							hasOnAct := strings.Contains(cd.LowerDesc(), "when this card is activated")
							if existing.Code == cd.ID {
								if !hasOnAct || st.ActivatedThisTurn[cd.ID] > 0 || lookup.IsHardOncePerTurn(cd.ID) {
									return -8.0
								}
							} else if !hasOnAct && st.ActivatedThisTurn[existing.Code] > 0 {
								sc -= 8.0
							}
						}
					}
					sc += openingBaitBonus(st, lookup, pr, pr.Activatables[idx])
					sc += cd.Scores[carddb.IdxDrawPower]*5.0 +
						cd.Scores[carddb.IdxStarter]*4.8 +
						cd.Scores[carddb.IdxExtender]*3.2 +
						cd.Scores[carddb.IdxBossPayoff]*2.0
					if ir.Flags.Has(carddb.IRSearch|carddb.IRDraw) && !hasOpponentDisruption(st, me, lookup) {
						sc += 1.5
					} else if ir.Flags.Has(carddb.IRSpecialSummon) {
						sc += 0.8
					}
					// Execute search/draw/field Spells before committing Normal Summon when uncontested
					// (when opponent has live disruption, keep cheap extenders ahead of primary starters as negate bait).
					if !hasOpponentDisruption(st, me, lookup) && (cd.Type&protocol.TypeSpell) != 0 && len(pr.Summonable) > 0 &&
						(cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxDrawPower] >= 0.5 || (cd.Type&protocol.TypeField) != 0) {
						sc += 2.0
					}
					// Starter preservation before hand-discard cost extenders (e.g. Normal Summon Mo Ye to reveal
					// Longyuan before activating Longyuan's discard effect from hand when opponent has no disruption).
					if uint32(pr.Activatables[idx].Location) == protocol.LocationHand &&
						(cd.Type&protocol.TypeMonster) != 0 && len(pr.Summonable) > 0 &&
						!hasOpponentDisruption(st, me, lookup) &&
						cardDiscardsOrSendsFromHandForCost(cd, lookup) &&
						hasUnactivatedStarterInSummonable(pr.Summonable, st, lookup) &&
						(st == nil || !hasExtraHandDiscardFodder(st.Players[me].Hand, pr.Activatables[idx].Code, st, lookup)) {
						sc -= 3.5
					}
					// Labrynth Cooclock: never discard in Main Phase without a Trap to set/set this turn and Labrynth access.
					if pr.Activatables[idx].Code == 2511 && st != nil && !hasLiveCooclockSetup(st, me, pr.SSetable, lookup) {
						sc -= 9.0
					}
					// Under opponent's Maxx "C" / Mulcharmy on Turn 1 or MP2, penalize non-boss Special Summon
					// extensions once an established interruption board is already online.
					if st != nil && st.LingeringDrawActive[opp] > 0 && !alreadyLethal &&
						(st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
						myMonsters >= 1 && hasEstablishedEndBoard(st, me, lookup) &&
						(ir.Flags.Has(carddb.IRSpecialSummon) || strings.Contains(cd.LowerDesc(), "special summon")) &&
						cd.Scores[carddb.IdxOmniNegate] < 0.6 && cd.Scores[carddb.IdxFloodgate] < 0.6 {
						sc -= 4.5
					}
					if isBoardBreaker(cd) {
						if oppMonsters > 0 || (st != nil && countSZone(st.Players[opp]) > 0) {
							sc += 4.5
						} else {
							sc -= 6.0 // Do not waste Raigeki/Duster on empty board
						}
						if hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
							sc += 6.0
						}
					}
					if (oppStyle == PlaystyleBurn || oppStyle == PlaystyleBackrowHeavy) && st != nil && countSZone(st.Players[opp]) > 0 {
						if lookup.MonsterEffects(cd.ID).Has(EffBackrowRemoval) {
							sc += 2.8 // Prioritize S/T removal against Burn & Trap-Heavy decks
						}
					}
					if hasOpponentDisruption(st, me, lookup) &&
						cd.Scores[carddb.IdxExtender] >= 0.5 && cd.Scores[carddb.IdxStarter] < 0.5 {
						// Cheap extender activations are useful negate bait before a primary starter.
						sc += 4.0
					}
					// Avoid activating Skill Drain / floodgates when we have strong effect bosses unless opponent has board
					if cd.RoleMask.Has(carddb.RoleFloodgate) {
						if oppMonsters > myMonsters {
							sc += 3.0
						} else {
							sc += 0.5
						}
					}
					// Static Lua & PSCT monster-effect adjustments: prefer non-targeting/non-destruction/tribute removal
					// against protected threats, burn closers at low opp LP, GY disruptors against populated opp GY,
					// avoid wasting control-steal/self-dodge blindly, and sequence summon locks later.
					if lookup != nil && st != nil {
						eff := lookup.MonsterEffects(cd.ID)
						oppHasUnaffected := false
						oppHasUntargetable := false
						oppHasIndesOrFloater := false
						for _, om := range st.Players[opp].MZone {
							if om == nil || !isFaceUpFieldCard(om) {
								continue
							}
							p := lookup.Protection(om.Code)
							if p.Has(ProtUnaffected) {
								oppHasUnaffected = true
							}
							if p.Has(ProtUntargetable) {
								oppHasUntargetable = true
							}
							if p.Has(ProtEffectIndestructible) || p.Has(ProtGYFloater) {
								oppHasIndesOrFloater = true
							}
						}
						if oppHasUnaffected && eff.Has(EffTributeOppRemove) {
							sc += 4.5
						}
						if oppHasUntargetable && lookup.HasNonTargetingRemoval(cd.ID) {
							sc += 2.8
						}
						if oppHasIndesOrFloater && lookup.HasNonDestructionRemoval(cd.ID) {
							sc += 1.8
						}
						if eff.Has(EffControlSteal) {
							if oppMonsters > 0 {
								sc += 2.8
							} else {
								sc -= 3.5
							}
						}
						if eff.Has(EffGYDisruption) {
							oppGYLen := len(st.Players[opp].Grave)
							if oppGYLen > 0 {
								sc += 2.2
								for _, g := range st.Players[opp].Grave {
									if gcd := lookup.Get(g.Code); gcd != nil && (gcd.Scores[carddb.IdxGYResource] >= 0.5 || lookup.Protection(g.Code).Has(ProtGYFloater)) {
										sc += 1.2
										break
									}
								}
							} else {
								sc -= 2.5
							}
						}
						if eff.Has(EffChainLock) && hasOpponentDisruption(st, me, lookup) {
							sc += 2.2
						}
						if eff.Has(EffFlipOrStatDebuff) && oppMonsters > 0 {
							sc += 2.0
						}
						if eff.Has(EffBurnOrTax) && st.Turn >= 2 && st.Players[opp].LP > 0 {
							if st.Players[opp].LP <= 2000 {
								sc += 5.5
							} else {
								sc += 1.0
							}
						}
						if eff.Has(EffSelfDodgeTagOut) && st.TurnPlayer == me && len(st.CurrentChain) == 0 && !hasOpponentDisruption(st, me, lookup) &&
							cd.Scores[carddb.IdxStarter] < 0.5 && cd.Scores[carddb.IdxExtender] < 0.5 {
							// Hold pure quick-effect self-dodge / tag-out for opponent disruption instead of burning it on an empty board.
							sc -= 2.2
						}
						// Spell & Trap tactical activation adjustments:
						if eff.Has(EffBackrowRemoval) {
							oppBackrow := countSZone(st.Players[opp])
							if oppBackrow > 0 {
								sc += 3.2
								for seq, os := range st.Players[opp].SZone {
									if os != nil && isFaceUpFieldCard(os) &&
										(isActiveFloodgate(os.Code, lookup.Get(os.Code), opp, uint8(protocol.LocationSZone), uint32(seq), st) ||
											lookup.MonsterEffects(os.Code).Has(EffFloodgateST|EffBoardProtectST)) {
										sc += 1.8
										break
									}
								}
							} else {
								sc -= 6.5 // Never fire MST/Cosmic Cyclone/Twin Twisters into empty opponent backrow
							}
						}
						if eff.Has(EffSearchTutor) {
							sc += 1.8
						}
						if eff.Has(EffSummonSpell) {
							sc += 2.2
							if eff.Has(EffTributeOppRemove) && oppMonsters >= 2 {
								sc += 2.0 // e.g. Super Polymerization breaking a multi-monster board
							}
						}
						isContOrFieldST := (cd.Type & (protocol.TypeContinuous | protocol.TypeField)) != 0
						if eff.Has(EffBoardProtectST) && !isContOrFieldST && st.TurnPlayer == me && len(st.CurrentChain) == 0 {
							sc -= 4.5 // Hold reactive protection Spells/Traps (Forbidden Lance, Starlight Road) for opponent removal
						}
						if eff.Has(EffBattleST) && !isContOrFieldST {
							sc -= 4.0 // Hold Battle-Phase Traps/Spells during Main Phase
						}
						if eff.Has(EffFloodgateST) && !cd.RoleMask.Has(carddb.RoleFloodgate) {
							if oppMonsters > myMonsters || st.Turn == 1 || st.Phase == protocol.PhaseMain2 {
								sc += 2.4
							}
						}
						// Specialty card-text mechanics: hand-rip, S/T-zone placement/equip, face-down banish,
						// deck-mill with deck-out guard, tokens/counters, Pendulum Scales, and LP-gain / alt-win.
						if eff.Has(EffHandRip) {
							if len(st.Players[opp].Hand) > 0 {
								sc += 3.0
							} else {
								sc -= 3.5 // Don't waste hand-rip when opponent's hand is empty
							}
						}
						if eff.Has(EffSTZonePlaceOrEquip) {
							if oppMonsters > 0 {
								sc += 2.4
							} else if countSZone(st.Players[me]) < 5 {
								sc += 1.4 // Self-setup (e.g. Centur-Ion / Crystal Beast)
							}
						}
						if eff.Has(EffFaceDownBanish) && oppMonsters > 0 {
							sc += 2.4
						}
						if eff.Has(EffDeckMill) {
							lowDesc := cd.LowerDesc()
							millsOpp := strings.Contains(lowDesc, "opponent's deck")
							if millsOpp {
								sc += 2.0
							} else if st.Players[me].DeckCount > 0 && st.Players[me].DeckCount <= 6 {
								sc -= 4.0 // Avoid decking ourselves out
							} else {
								sc += 2.2
							}
						}
						if eff.Has(EffTokenOrCounter) {
							if myMonsters < 5 {
								sc += 1.8
							}
						}
						if eff.Has(EffPendulumScale) && uint32(pr.Activatables[idx].Location) == protocol.LocationHand {
							// Reward setting Pendulum Scales when our S/T zone has room.
							if countSZone(st.Players[me]) < 5 {
								sc += 1.8
							}
						}
						if eff.Has(EffLPGainOrAltWin) {
							if strings.Contains(cd.LowerDesc(), "you win the duel") {
								sc += 8.0
							} else if st.Players[me].LP > 0 && st.Players[me].LP <= 3000 {
								sc += 2.5
							}
						}
						if hasOpponentDisruption(st, me, lookup) && ir.HasCost && !ir.Costs.Has(carddb.CostSendDeck|carddb.CostDestroy|carddb.CostDetach) && !isBoardBreaker(cd) {
							sc -= 1.2
						}
						if (ir.SummonLimit != nil || !ir.Flags.Has(carddb.IRActivated) && lookup.SummonLockKind(cd.ID) != "") && len(pr.Activatables) > 1 && !isBoardBreaker(cd) {
							sc -= 1.4
						}
					}
					sc -= selfHarmActivationPenalty(cd, st, me, lookup)
					// Guard single-target field destruction / negation ignition effects (e.g. Baronne de Fleur destroy,
					// Chixiao monster negate when opp has 0 monsters, Dragite excavate-bounce when opp has 0 cards)
					// so we never pop or negate our own board or whiff into an empty opponent board.
					if st != nil {
						oppBackrow := countSZone(st.Players[opp])
						if oppMonsters == 0 && oppBackrow == 0 &&
							isEmptyBoardFieldDestructOrNegate(cd, pr.Activatables[idx].Desc, lookup) {
							sc -= 14.0
						} else if oppMonsters == 0 &&
							isEmptyMonsterBoardSelfNegate(cd, pr.Activatables[idx].Desc, lookup) {
							sc -= 14.0
						}
					}
				}
				if lookup != nil && lookup.CardOverrides != nil {
					sc += lookup.CardOverrides.IdleAdjustment(pr.Activatables[idx].Code, me, st)
				}
				return capIfLethal(sc)
			}
		case 6: // To Battle Phase
			if alreadyLethal {
				return 18.0
			}
			if canBreakBoardInBattle(st, me) {
				return 21
			}
			if st != nil && myMonsters > 0 && oppMonsters > 0 {
				for i, m := range st.Players[me].MZone {
					if m != nil && m.Position&protocol.PosFaceUpAttack != 0 && (hasEquip(st, me, uint32(i), moonMirrorShield) || hasEquip(st, me, uint32(i), powerOfGuardians)) {
						return 6
					}
				}
			}
			if myAttackMonsters > 0 && oppMonsters == 0 && totalDirectATK > 0 {
				return 6.0 + math.Min(float64(totalDirectATK)/1500.0, 4.5)
			}
			if myAttackMonsters > 0 && (oppMonsters == 0 || maxMyATK >= minOppATK || hasLiveReflectAttacker(st, me, opp, lookup)) {
				return 5.5
			}
			if st == nil && myMonsters > 0 && (oppMonsters == 0 || maxMyATK >= minOppATK) {
				return 5.0
			}
			return 0.3
		case 7: // To End Phase
			// Under opponent's Maxx "C" / Mulcharmy with no lethal window this turn, pivot to a tight
			// human-style compromise board (G-uke) once live interruption is established and Traps are set.
			if st != nil && st.LingeringDrawActive[opp] > 0 && !alreadyLethal &&
				(st.Turn == 1 || !pr.CanBP || st.Phase == protocol.PhaseMain2) &&
				hasEstablishedEndBoard(st, me, lookup) {
				if hasUnsetDisruptiveBackrow(pr.SSetable, st, me, lookup) {
					return 6.8 // Let cmdType==4 set live Traps/Quick-Plays first (0 draws), then pass turn
				}
				return 11.5
			}
			// When we already control a strong established end-board on Turn 1 or Main Phase 2,
			// give End Phase a realistic prior so MCTS always tests stopping cleanly instead of
			// over-extending into destructive Link/Tribute lines.
			if st != nil && myMonsters >= 1 && (st.Turn == 1 || st.Phase == protocol.PhaseMain2) &&
				hasEstablishedEndBoard(st, me, lookup) {
				// An established interaction board is a good stopping point, but a
				// live Extra Deck or engine extension should still be explored. This
				// keeps a single negate plus an unused combo body from looking as good
				// as a finished board in shallow rollouts.
				if hasLiveMainPhaseCombo(pr, lookup) && st.Phase == protocol.PhaseMain1 && st.Turn == 1 {
					return 2.4
				}
				return 4.2
			}
			return 1.2
		case 8: // Shuffle Hand
			return -10.0 // Never waste steps shuffling hand
		}

	case *protocol.SelectBattleCmdPrompt:
		if len(resp) < 4 {
			return 0
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmdType := v & 0xffff
		idx := int(v >> 16)
		switch cmdType {
		case 0: // Activate in BP
			if idx < len(pr.Activatables) {
				if isOnFieldCardDisabled(st, me, pr.Activatables[idx].Location, pr.Activatables[idx].Sequence) {
					// Never repeatedly activate a negated on-field card's ignition effect (e.g. Impermed
					// Accesscode Talker banishing its own GY + itself 5 times while negated).
					return -12.0
				}
				act := pr.Activatables[idx]
				cd := lookup.Get(act.Code)
				ir := cd.EffectFor(act.Desc, act.Location)
				if unsafeActivation(ir, st, me, oppMonsters) {
					return -12
				}
				sc := 5.0 - activationRisk(ir, st, me, lookup)
				if cd != nil {
					eff := lookup.MonsterEffects(cd.ID)
					// Never waste opponent-turn lingering draw handtraps (Maxx "C", Mulcharmys)
					// or non-combat handtraps during our own Battle Phase.
					isPureOwnBPHT := isLingerDrawHandTrap(cd) || isLingeringDrawHandtrap(cd.ID) ||
						((cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) &&
							!cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) &&
							cd.Scores[carddb.IdxStarter] < 0.5 && cd.Scores[carddb.IdxExtender] < 0.5 &&
							!eff.Has(EffBattleTrickOrLock|EffBattleST))
					if isPureOwnBPHT && (st == nil || st.TurnPlayer == me) {
						return -6.0
					}
					if isBoardBreaker(cd) && hasOpponentDisruption(st, me, lookup) && (st == nil || st.SelfBoardBreakersUsed == 0) {
						sc += 6.0
					}
					if eff.Has(EffBattleTrickOrLock) {
						sc += 3.2
					}
					if eff.Has(EffBattleST) {
						sc += 4.0
					}
					if eff.Has(EffBoardProtectST) {
						sc += 2.0
					}
					if eff.Has(EffControlSteal|EffFlipOrStatDebuff|EffNonDestructRemoval) && oppMonsters > 0 {
						sc += 2.2
					}
					if st != nil && eff.Has(EffBurnOrTax) && st.Players[opp].LP > 0 && st.Players[opp].LP <= 2000 {
						sc += 5.0
					}
					sc -= selfHarmActivationPenalty(cd, st, me, lookup)
				}
				return sc
			}
			return 5.0
		case 1: // Attack
			if idx < len(pr.Attackables) {
				atkCard := pr.Attackables[idx]
				if st != nil {
					plan := SolveBattlePhase(st, me, pr, lookup)
					if len(plan.Attacks) > 0 {
						for attackIdx, planned := range plan.Attacks {
							if planned.AttackerSeq != atkCard.Sequence {
								continue
							}
							if attackIdx == 0 {
								if plan.Lethal {
									return 16.0 + math.Min(float64(plan.Damage), 8000.0)/8000.0
								}
								return 13.0 + math.Max(-2.0, math.Min(plan.Score, 3.0))*0.25
							}
							if plan.Lethal {
								return 14.5
							}
							return 7.0
						}
						return -3.0 // the solver omitted a crash or otherwise harmful attack
					}
					// A printed ATK comparison would undo the solver's decision
					// to skip an attack into a battle-triggered equip.
					if hasBattleEquip(st) && oppMonsters > 0 && !atkCard.DirectAttackable {
						return -3
					}
					if atkCard.DirectAttackable {
						if attacker, ok := attackerAt(st, me, atkCard.Sequence, atkCard.Code, lookup); ok &&
							attacker.prot.Has(ProtOpponentNoBattleDamage) {
							return -3.0
						}
					}
				}
				cd := lookup.Get(atkCard.Code)
				myATK := int32(0)
				if st != nil && int(atkCard.Sequence) < 7 && st.Players[me].MZone[atkCard.Sequence] != nil {
					myATK = effectiveATK(st.Players[me].MZone[atkCard.Sequence], lookup)
				} else if cd != nil {
					myATK = cd.ATK
				}
				if myATK <= 0 {
					return 1.0
				}
				if oppMonsters == 0 || atkCard.DirectAttackable {
					// Prefer the lowest-ATK direct attacker first to play around battle traps.
					return 14.0 - math.Min(float64(myATK), 8000.0)/2000.0
				}
				if myATK >= minOppATK {
					return 11.0 - math.Min(float64(myATK-minOppATK), 6000.0)/6000.0
				}
				return -3.0
			}
		case 2: // To Main Phase 2
			return 2.5
		case 3: // To End Phase
			return 1.5
		}

	case *protocol.SelectChainPrompt:
		if len(resp) < 4 {
			return 0
		}
		choice := int32(binary.LittleEndian.Uint32(resp[:4]))
		var topLink *state.ChainLink
		topIsOpponent := false
		if st != nil && len(st.CurrentChain) > 0 {
			topLink = &st.CurrentChain[len(st.CurrentChain)-1]
			topIsOpponent = (topLink.Controller & 0x1) == opp
		}
		ownOptionalTriggers := 0
		for _, ch := range pr.Chains {
			if ch.Loc.Controller&0x1 == me {
				ownOptionalTriggers++
			}
		}
		preferAshableChainOne := st != nil && !pr.Forced && len(st.CurrentChain) == 0 && ownOptionalTriggers >= 2
		preferChainBlock := st != nil && !pr.Forced && len(st.CurrentChain) == 1 && !topIsOpponent
		if choice < 0 {
			// Pass chain: beat our own negates (-8.0) and reactive disruptions (0.5),
			// while still allowing simultaneous own triggers/extenders (5.5..14.0) on CL3+!
			if topLink != nil && !topIsOpponent {
				return 3.0
			}
			return 2.0
		}
		if int(choice) < len(pr.Chains) {
			ch := pr.Chains[choice]
			cd := lookup.Get(ch.Code)
			ir := cd.EffectFor(ch.Desc, ch.Loc.Location)
			if !pr.Forced && unsafeActivation(ir, st, me, oppMonsters) {
				return -8
			}
			if !pr.Forced && ir.LPCost > 0 {
				defer func() { score -= activationRisk(ir, st, me, lookup) }()
			}
			if score, ok := predictedChainScore(st, lookup, pr, ch); ok {
				return score
			}
			if ch.Code == evenlyMatched && st != nil {
				// During resolution we also control the copy played from hand.
				ours := myMonsters + countSZone(st.Players[me])
				if uint32(ch.Loc.Location) == protocol.LocationHand {
					ours++
				}
				if oppMonsters+countSZone(st.Players[opp]) > ours {
					return 14
				}
				return -2
			}
			// Counter Traps can negate an inherent Summon before a chain exists.
			if topLink == nil && st != nil && st.TurnPlayer == opp && (ch.Code == solemnStrike || ch.Code == solemnJudgment || ch.Code == thunderKing) {
				switch ch.Code {
				case solemnStrike:
					return 11
				case solemnJudgment:
					return 9
				default:
					return 7
				}
			}
			if topIsOpponent && (ch.Code == darkBribe || ch.Code == solemnAccusation || ch.Code == redReboot) && !topLink.Negated {
				return 10
			}
			if topLink != nil && !topIsOpponent && (ch.Code == mirrorForce || ch.Code == solemnAccusation || ch.Code == darkBribe || ch.Code == solemnJudgment || ch.Code == solemnStrike) {
				return -4
			}
			if cd == nil {
				return 3.0
			}
			isOwnTrigger := ch.Loc.Controller&0x1 == me
			eff := lookup.MonsterEffects(ch.Code)
			// Labrynth Cooclock (2511): never shotgun in Draw/Standby Phase or on opponent's turn without
			// an active Labrynth monster + same-turn Trap-setting follow-up (fixes Turn-1 DP self-discard).
			if ch.Code == 2511 && st != nil {
				if st.TurnPlayer == opp {
					if !hasOppTurnCooclockCombo(st, me, lookup) {
						return -5.0
					}
					return 7.5
				}
				if (st.Phase == protocol.PhaseDraw || st.Phase == protocol.PhaseStandby) && !hasLiveCooclockSetup(st, me, nil, lookup) {
					return -4.0
				}
			}
			// Precision Called by the Grave (24224830): snipe opponent hand traps / GY effects whose monster
			// is actually in opponent's GY, and never waste Called by on our own turn against non-GY cards.
			if ch.Code == 24224830 && st != nil {
				if !oppHasMonsterInGrave(st.Players[opp].Grave, lookup) {
					return -5.0
				}
				if topIsOpponent && topLink != nil && !topLink.Negated {
					if oppHasCodeInGrave(st.Players[opp].Grave, topLink.Code) {
						return 15.5 + chokePointThreat(lookup.Get(topLink.Code), st)*2.0
					}
					if topCard := lookup.Get(topLink.Code); topCard != nil {
						lowTop := topCard.LowerDesc()
						if strings.Contains(lowTop, "gy") && (strings.Contains(lowTop, "special summon") || strings.Contains(lowTop, "add") || strings.Contains(lowTop, "target")) {
							return 9.5
						}
					}
					if st.TurnPlayer == me {
						return 0.4 // Hold Called by on own turn for Ash / Maxx "C" / Veiler / GY triggers
					}
				}
			}
			// In opponent's empty Draw Phase, hold non-floodgate, non-lingering-draw hand quick effects.
			if st != nil && st.TurnPlayer == opp && !topIsOpponent && st.Phase == protocol.PhaseDraw &&
				uint32(ch.Loc.Location) == protocol.LocationHand &&
				!isLingeringDrawHandtrap(ch.Code) && !isLingerDrawHandTrap(cd) &&
				!cd.RoleMask.Has(carddb.RoleFloodgate) && cd.Scores[carddb.IdxFloodgate] < 0.5 &&
				ch.Code != 91800273 && ch.Code != 34267821 {
				return 0.4
			}
			// Opponent-turn draw hand traps (e.g. Maxx "C", Mulcharmy Fuwalos/Purulia/Meowls):
			// On our own turn, ONLY chain if opponent's chain link actually Special Summons (e.g. Bystial/Nibiru/Havnis);
			// never burn Maxx "C" on Ash Blossom / Imperm / Called by on our own turn!
			if isLingerDrawHandTrap(cd) {
				if st != nil && st.TurnPlayer == me {
					if topIsOpponent && topLink != nil {
						if topCard := lookup.Get(topLink.Code); topCard != nil && strings.Contains(topCard.LowerDesc(), "special summon") {
							return 12.0
						}
					}
					return -6.0
				}
				if topIsOpponent {
					if st != nil && (st.Phase == protocol.PhaseEnd || st.Phase == protocol.PhaseBattleStart || st.Phase == protocol.PhaseBattleStep || st.Phase == protocol.PhaseBattle) {
						if topLink == nil {
							return 0.4
						}
						if topCard := lookup.Get(topLink.Code); topCard == nil || !strings.Contains(topCard.LowerDesc(), "special summon") {
							return 0.5
						}
					}
					return 14.5
				}
				if st != nil && st.TurnPlayer == opp {
					if st.Phase == protocol.PhaseBattleStart || st.Phase == protocol.PhaseBattleStep ||
						st.Phase == protocol.PhaseDamage || st.Phase == protocol.PhaseDamageCal ||
						st.Phase == protocol.PhaseBattle || st.Phase == protocol.PhaseMain2 || st.Phase == protocol.PhaseEnd {
						return 0.4
					}
					return 7.5
				}
				return 0.5
			}
			// Guard single-target field destruction / negation triggers (e.g. Mereologic Aggregator GY negate)
			// when opponent has no field cards and we are NOT chaining to an opponent activation (so on-field
			// Omni-Negates like Baronne de Fleur chaining to an opponent's hand spell still negate normally!).
			if st != nil && !topIsOpponent && oppMonsters == 0 && countSZone(st.Players[opp]) == 0 &&
				isEmptyBoardFieldDestructOrNegate(cd, ch.Desc, lookup) {
				return -6.0
			}
			isGYOrBanishTrigger := uint32(ch.Loc.Location) == protocol.LocationGrave || uint32(ch.Loc.Location) == protocol.LocationRemoved
			isGYQuickDisrupt := isGYOrBanishTrigger && eff.Has(EffGYDisruption) &&
				strings.Contains(cd.LowerDesc(), "(quick effect)")
			isNegate := isChainActivationNegate(cd, ch.Loc.Location, eff, ir)
			if !pr.Forced {
				if sc, ok := defensiveChainScore(st, me, cd, ir, eff, isNegate, lookup); ok {
					return sc
				}
			}
			isDisrupt := isGYQuickDisrupt || (!isGYOrBanishTrigger && (isNegate || cd.RoleMask.Has(carddb.RoleQuickDisruption|carddb.RoleHandTrap) ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxHandTrap] >= 0.5 ||
				eff.Has(EffSelfDodgeTagOut|EffGYDisruption|EffFlipOrStatDebuff|EffNonDestructRemoval|EffControlSteal|EffBoardProtectST|EffBackrowRemoval|EffBattleST|EffHandRip)))
			if ir.Flags.Has(carddb.IRQuick) && ir.Flags.Has(carddb.IRDestroy|carddb.IRBanish|carddb.IRMonsterOnly|carddb.IRBackrowOnly) && !ir.Flags.Productive() {
				isDisrupt = true
			}
			if ir.Flags.Productive() && !ir.Flags.Has(carddb.IRQuick) {
				isDisrupt = false
			}
			// Hand-based Special Summon extenders/triggers (e.g. Lady Labrynth, Arias, Sharvara, March Hare,
			// Scareclaw Kashtira) should not be suppressed as reactive disruptions when they are our own engine plays.
			if isDisrupt && !isNegate && uint32(ch.Loc.Location) == protocol.LocationHand && (cd.Type&protocol.TypeMonster) != 0 &&
				(cd.Scores[carddb.IdxStarter] >= 0.45 || cd.Scores[carddb.IdxExtender] >= 0.45 ||
					cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender)) &&
				!eff.Has(EffGYDisruption|EffBackrowRemoval|EffBoardProtectST) {
				isDisrupt = false
			}
			// Non-Quick-Effect on-summon starter/extender triggers (e.g. Tearlaments Kitkallos, Reinoheart,
			// Albion the Branded Dragon) are proactive engine triggers, never reactive disruptions to hold on own turn.
			if isDisrupt && !isNegate && isOwnTrigger && !isGYOrBanishTrigger &&
				(cd.Type&protocol.TypeMonster) != 0 &&
				(cd.Scores[carddb.IdxStarter] >= 0.45 || cd.Scores[carddb.IdxExtender] >= 0.45 ||
					cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender)) {
				lowCD := cd.LowerDesc()
				if !strings.Contains(lowCD, "(quick effect)") &&
					(strings.Contains(lowCD, "if this card is normal or special summoned") ||
						strings.Contains(lowCD, "if this card is special summoned") ||
						strings.Contains(lowCD, "if this card is fusion summoned") ||
						strings.Contains(lowCD, "if this card is synchro summoned") ||
						strings.Contains(lowCD, "if this card is xyz summoned") ||
						strings.Contains(lowCD, "if this card is link summoned")) {
					isDisrupt = false
				}
			}
			// SEGOC chain-blocking: only elevate non-disruptive simultaneous triggers (never fire traps or
			// GY quick disruptions like Tearlaments Sulliek / Mudora / Keldo in opponent's Draw/Standby Phase!).
			if !isDisrupt && isOwnTrigger && preferAshableChainOne && (ir.Flags.Has(carddb.IRDeckEffect) || !ir.Flags.Has(carddb.IRActivated) && isAshableDeckTrigger(cd)) &&
				!(st != nil && st.TurnPlayer == opp && (st.Phase == protocol.PhaseDraw || st.Phase == protocol.PhaseStandby)) {
				return 14.0 + cd.Scores[carddb.IdxStarter]
			}
			if isDisrupt {
				if isNegate && topLink != nil && !topIsOpponent {
					// Never negate our own effect!
					return -8.0
				}
				if isNegate && topLink != nil && topIsOpponent && topLink.Negated {
					// Do not waste a negate on an opponent chain link that is already negated/disabled.
					return -6.0
				}
				// Board-protection Spells/Traps (e.g. Starlight Road, Huge Revolution, My Body as a Shield, Forbidden Lance):
				// strongly chain against opponent board breakers/removal; hold on an empty chain.
				if eff.Has(EffBoardProtectST) && !isNegate {
					if topIsOpponent {
						topCard := lookup.Get(topLink.Code)
						topThreat := chokePointThreat(topCard, st)
						if topCard != nil && (isBoardBreaker(topCard) || topCard.RoleMask.Has(carddb.RoleQuickDisruption) ||
							lookup.MonsterEffects(topLink.Code).Has(EffNonDestructRemoval|EffBackrowRemoval|EffControlSteal|EffFlipOrStatDebuff)) {
							return 8.5 + topThreat*1.5
						}
						return 5.5 + topThreat*1.5
					}
					return 0.5 // Below Pass (2.0): hold reactive protection S/T for opponent removal
				}
				// Backrow removal Quick-Play Spells / Traps (e.g. MST, Cosmic Cyclone, Twin Twisters, Olenoides):
				// chaining to an opponent's Field/Continuous Spell or Trap makes it resolve without effect!
				if eff.Has(EffBackrowRemoval) && !isNegate {
					if topIsOpponent {
						topCard := lookup.Get(topLink.Code)
						if topCard != nil && (topCard.Type&(protocol.TypeField|protocol.TypeContinuous|protocol.TypeEquip)) != 0 {
							return 7.8 + chokePointThreat(topCard, st)*1.5
						}
					}
					if st != nil && countSZone(st.Players[opp]) == 0 {
						return -4.0 // Never fire S/T removal into empty opponent backrow
					}
				}
				// Battle Traps & combat Quick-Plays (e.g. Mirror Force, Magic Cylinder, Waboku, Threatening Roar, Evenly Matched):
				// strongly reward firing in Battle Phase; hold in Main Phase unless opponent is threatening board.
				if eff.Has(EffBattleST) && !isNegate && st != nil {
					inBP := st.Phase == protocol.PhaseBattleStart || st.Phase == protocol.PhaseBattleStep || st.Phase == protocol.PhaseBattle || st.Phase == protocol.PhaseDamage
					if inBP {
						return 8.0
					}
					if st.TurnPlayer == me && len(st.CurrentChain) == 0 {
						return 0.4
					}
				}
				// Self-dodge / tag-out quick effects (e.g. S:P Little Knight, I:P Masquerena, Redoer):
				// strongly reward chaining against opponent removal/negates/board-breakers; hold on empty own turn.
				if eff.Has(EffSelfDodgeTagOut) && !isNegate {
					if topIsOpponent {
						topCard := lookup.Get(topLink.Code)
						topThreat := chokePointThreat(topCard, st)
						if topCard != nil && (isBoardBreaker(topCard) || topCard.RoleMask.Has(carddb.RoleNegate|carddb.RoleOmniNegate|carddb.RoleQuickDisruption) ||
							lookup.MonsterEffects(topLink.Code).Has(EffNonDestructRemoval|EffControlSteal|EffFlipOrStatDebuff|EffTributeOppRemove)) {
							return 8.2 + topThreat*1.5
						}
						return 5.0 + topThreat*2.0
					}
					if st != nil && st.TurnPlayer == me && len(st.CurrentChain) == 0 {
						return 0.6 // Below Pass (2.0): preserve dodge/tag-out for opponent disruption
					}
				}
				// GY disruption quick effects (e.g. Bystials, D.D. Crow, Called by the Grave, Mudora/Keldo, S:P):
				// strongly reward chaining when opponent has GY targets, especially against opponent hand traps / GY effects.
				if eff.Has(EffGYDisruption) && !isNegate && st != nil {
					lowCD := cd.LowerDesc()
					isOwnSummonTrigger := strings.Contains(lowCD, "if this card is fusion summoned") ||
						strings.Contains(lowCD, "if this card is synchro summoned") ||
						strings.Contains(lowCD, "if this card is xyz summoned") ||
						strings.Contains(lowCD, "if this card is link summoned")
					if len(st.Players[opp].Grave) == 0 && !isOwnSummonTrigger {
						return 0.4 // Below Pass (2.0): nothing in opponent GY to disrupt
					}
					if topIsOpponent {
						topCard := lookup.Get(topLink.Code)
						topThreat := chokePointThreat(topCard, st)
						bonus := 0.0
						if topCard != nil && (topCard.RoleMask.Has(carddb.RoleHandTrap|carddb.RoleGYResource) || topCard.Scores[carddb.IdxHandTrap] >= 0.5) {
							bonus = 1.5
						}
						return 6.2 + topThreat*2.2 + bonus
					}
					// On an empty chain, hold reactive GY disruptions (Mudora, Keldo, Called by the Grave, D.D. Crow)
					// during our own turn and opponent's Draw/Standby Phase so we actually snipe their GY activations.
					if !isOwnSummonTrigger && (st.TurnPlayer == me || st.Phase == protocol.PhaseDraw || st.Phase == protocol.PhaseStandby) {
						return 0.5
					}
				}
				// Hand-rip quick effects / Traps (e.g. Mind Crush, Appointer, Lovely Labrynth):
				// strongly reward firing when opponent has cards in hand; hold when opponent hand is empty.
				if eff.Has(EffHandRip) && !isNegate && st != nil {
					if len(st.Players[opp].Hand) == 0 {
						return 0.4 // Below Pass (2.0): opponent has no cards in hand
					}
					if topIsOpponent || st.TurnPlayer == opp {
						return 6.8
					}
				}
				var cpTable *ChokePointTable
				if lookup != nil {
					cpTable = lookup.ChokePoints
				}
				if nibScore, handled := cpTable.EvaluateNibiru(ch.Code, st, me, opp, topLink, topIsOpponent, lookup); handled {
					return nibScore
				}
				// Lingering draw handtraps (Maxx "C", Mulcharmy Fuwalos / Purulia / Meowls):
				// never gate behind isLimitedNegate/oppMonsters>0; fire on opponent's Special Summon chain
				// or proactively in opponent's Standby / Main Phase 1 (avoiding End Phase & own turn).
				if isLingeringDrawHandtrap(ch.Code) && st != nil {
					alreadyChained := false
					for _, cl := range st.CurrentChain {
						if cl.Controller == me && cl.Code == ch.Code {
							alreadyChained = true
							break
						}
					}
					if alreadyChained {
						return 0.2
					}
					if topIsOpponent {
						topCard := lookup.Get(topLink.Code)
						if topCard != nil && strings.Contains(topCard.LowerDesc(), "special summon") {
							return 10.5
						}
						if st.TurnPlayer == opp && st.Phase != protocol.PhaseEnd {
							return 8.5
						}
						return 0.5
					}
					if st.TurnPlayer == opp {
						if st.Phase == protocol.PhaseStandby {
							return 8.2
						}
						if st.Phase == protocol.PhaseMain1 {
							return 7.8
						}
					}
					return 0.4
				}
				isTrapDisrupt := (cd.Type & protocol.TypeTrap) != 0
				if topIsOpponent {
					topCard := lookup.Get(topLink.Code)
					if isTrapDisrupt && topCard != nil && (topCard.Type&protocol.TypeMonster) != 0 {
						prot := CardProtections(topCard)
						if lookup != nil {
							prot |= lookup.Protection(topLink.Code)
						}
						if prot.Has(ProtTrapImmune) || prot.Has(ProtUnaffected) {
							// Do not waste Trap negates (e.g. Impermanence) on Trap-immune monsters like Traptrix Sera.
							return -4.0
						}
					}
					// Avoid double-negating the same chain unless the opponent chained a counter-negate on top.
					topIsOppNegate := topCard != nil && (topCard.RoleMask.Has(carddb.RoleNegate) || topCard.RoleMask.Has(carddb.RoleOmniNegate) ||
						topCard.Scores[carddb.IdxNegate] >= 0.5 || topCard.Scores[carddb.IdxOmniNegate] >= 0.5)
					if isNegate && !topIsOppNegate && hasOwnNegateInChain(st, me, lookup) {
						return -6.0
					}
					threat := chokePointThreat(topCard, st)
					if lookup != nil && lookup.ReplayPriors != nil {
						threat = math.Max(0, math.Min(2.8, threat+lookup.ReplayPriors.ChokePointThreatBonus(topLink.Code)))
					}
					// Data-driven choke-point table (data/chokepoints.json) adjustments.
					var cpEval ChokePointEval
					if cpTable != nil {
						cpEval = cpTable.EvaluateChain(ch.Code, topLink.Code, lookup)
						if cpEval.Matched {
							threat = math.Max(0, math.Min(3.2, threat+cpEval.ThreatDelta))
						}
					}
					// Urgency boost against board wipes, control-steal, summon-locks, face-down banish, hand-rip, alt-win, burn, or lethal.
					urgent := cpEval.MustInterrupt
					topEff := lookup.MonsterEffects(topLink.Code)
					oppStyle := DetectOpponentPlaystyle(st, me, lookup)
					// A one-for-one search often baits a negate. When it is their
					// last card and they have no monster engine, stop the search.
					if isNegate && cpEval.HoldBait && len(st.Players[opp].Hand) == 0 && oppMonsters == 0 &&
						countSZone(st.Players[opp]) <= 1 && topCard.EffectFor(topLink.Desc, topLink.Location).Flags.Has(carddb.IRSearch) {
						urgent = true
					}
					if topCard != nil && (topCard.RoleMask.Has(carddb.RoleBoardBreaker) || topCard.Scores[carddb.IdxBoardBreaker] >= 0.6 ||
						topEff.Has(EffControlSteal|EffSummonLock|EffMacroRedirect|EffTributeOppRemove|EffFaceDownBanish|EffHandRip) ||
						strings.Contains(topCard.LowerDesc(), "you win the duel")) {
						threat += 0.65
						urgent = true
					}
					isBurnThreat := topEff.Has(EffBurnOrTax) || (topCard != nil && strings.Contains(topCard.LowerDesc(), "inflict") && strings.Contains(topCard.LowerDesc(), "damage"))
					if isBurnThreat && (oppStyle == PlaystyleBurn || (st != nil && st.Players[me].LP > 0 && st.Players[me].LP <= 3000)) {
						threat += 0.60
						urgent = true
					}
					if oppStyle == PlaystyleBackrowHeavy && topCard != nil && (topCard.Type&(protocol.TypeTrap|protocol.TypeContinuous|protocol.TypeField)) != 0 {
						threat += 0.30
					}
					if lookup != nil && lookup.CardOverrides != nil {
						if oppOv := lookup.CardOverrides.Get(topLink.Code); oppOv != nil && oppOv.MustNegateBeforeEffect {
							threat += 0.8
							urgent = true
						}
					}
					if incomingLethal(st, me, lookup) {
						threat += 0.55
						urgent = true
					}
					isLimitedNegate := cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleOmniNegate) ||
						cd.Scores[carddb.IdxHandTrap] >= 0.5 || cd.Scores[carddb.IdxOmniNegate] >= 0.5
					if isLimitedNegate && !urgent && (cpEval.AvoidedHT || cpEval.HoldBait) {
						// Hold this hand trap against known bait or sub-optimal targets (below Pass = 2.0).
						return 0.4 + math.Min(threat, 1.0)*1.0
					}
					if isLimitedNegate && !urgent && threat < 0.35 {
						// Hold limited HandTrap / OmniNegate against low-value or bait effects (below Pass = 2.0).
						return 0.5 + threat*3.0
					}
					// Disruption economy: spend on-field OPT/narrow negates before single-use hand traps or omni-negates.
					economyBonus := 0.0
					if uint32(ch.Loc.Location)&protocol.LocationOnField != 0 {
						economyBonus += 0.8
					}
					if !(cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.Scores[carddb.IdxOmniNegate] >= 0.5) {
						economyBonus += 0.6
					}
					ovDelta := 0.0
					if lookup != nil && lookup.CardOverrides != nil {
						ovDelta = lookup.CardOverrides.ChainAdjustment(ch.Code, topLink, true, true)
					}
					return 2.5 + threat*7.5 + economyBonus + cd.Scores[carddb.IdxNegate]*1.0 + ovDelta + cpEval.ChainBonus
				}
				ovDelta := 0.0
				if lookup != nil && lookup.CardOverrides != nil {
					ovDelta = lookup.CardOverrides.ChainAdjustment(ch.Code, topLink, false, true)
				}
				if st != nil && st.TurnPlayer == opp && (oppMonsters > 0 || countSZone(st.Players[opp]) > 0) {
					// On an empty chain during opponent's Draw Phase, hold reactive Traps/Quick Effects until
					// opponent commits to Standby/Main Phase plays.
					if st.Phase == protocol.PhaseDraw {
						return 0.5 + ovDelta
					}
					// On an empty chain, avoid firing Trap disruptions when all opponent monsters are Trap-immune,
					// and hold non-draw monster negates (Imperm/Veiler) until an effect actually activates —
					// EXCEPT when opponent controls a continuous/boss threat or is entering Battle/End Phase with threats!
					isLingerDrawHT := isLingeringDrawHandtrap(ch.Code) || isLingerDrawHandTrap(cd)
					if isTrapDisrupt && oppMonsters > 0 && allOppMonstersTrapImmune(st, opp, lookup) {
						return -2.0
					}
					inLateOppPhase := st.Phase == protocol.PhaseBattleStart || st.Phase == protocol.PhaseBattleStep ||
						st.Phase == protocol.PhaseBattle || st.Phase == protocol.PhaseEnd
					hasBossOrThreat := hasOppContinuousOrBossThreat(st, opp, lookup)
					oppLethal := incomingLethal(st, me, lookup)
					if isNegate && !isLingerDrawHT && !hasBossOrThreat && !inLateOppPhase && !oppLethal {
						return 1.0 + ovDelta // Below Pass (2.0): wait for an activated choke-point effect
					}
					// If opponent already has a live boss/floodgate or lethal/Battle Phase threat, do not let
					// HoldForOppChain starve out firing Imperm/Called by the Grave on an empty chain.
					if (hasBossOrThreat || inLateOppPhase || oppLethal) && ovDelta < 0 {
						ovDelta = 0
					}
					return 6.5 + ovDelta
				}
				return 0.5 + ovDelta
			}
			ovDelta := 0.0
			if lookup != nil && lookup.CardOverrides != nil {
				ovDelta = lookup.CardOverrides.ChainAdjustment(ch.Code, topLink, topIsOpponent, false)
			}
			// Proactive chainable starters/extenders/triggers
			if isOwnTrigger && preferChainBlock {
				return 11.0 + cd.Scores[carddb.IdxStarter]*2.0 + cd.Scores[carddb.IdxExtender] + ovDelta
			}
			return 5.5 + cd.Scores[carddb.IdxStarter]*2.0 + cd.Scores[carddb.IdxExtender]*1.5 + cd.Scores[carddb.IdxDrawPower]*2.5 + ovDelta
		}

	case *protocol.SelectEffectYNPrompt:
		if len(resp) < 4 {
			return 0
		}
		yes := int32(binary.LittleEndian.Uint32(resp[:4])) == 1
		cd := lookup.Get(pr.Code)
		if yes {
			ir := cd.EffectFor(pr.Desc, pr.Loc.Location)
			if ir.LPCost > 0 {
				defer func() { score -= activationRisk(ir, st, me, lookup) }()
			}
			if unsafeActivation(ir, st, me, oppMonsters) {
				return 0.2
			}
			// Chain-link awareness for optional negate effects: never negate our own chain link,
			// never double-negate an already-negated opponent link, and skip Trap-immune targets.
			if cd != nil && st != nil && len(st.CurrentChain) > 0 {
				var eff MonsterEffectMask
				if lookup != nil {
					eff = lookup.MonsterEffects(pr.Code)
				}
				if isChainActivationNegate(cd, pr.Loc.Location, eff, ir) {
					topLink := st.CurrentChain[len(st.CurrentChain)-1]
					if topLink.Negated || (topLink.Controller&0x1) == me && !ir.Flags.Has(carddb.IROpponentOnly) {
						return 0.2
					}
					topCard := lookup.Get(topLink.Code)
					if (cd.Type&protocol.TypeTrap) != 0 && topCard != nil && (topCard.Type&protocol.TypeMonster) != 0 {
						prot := CardProtections(topCard)
						if lookup != nil {
							prot |= lookup.Protection(topLink.Code)
						}
						if prot.Has(ProtTrapImmune) || prot.Has(ProtUnaffected) {
							return 0.3
						}
					}
					topIsOppNegate := topCard != nil && (topCard.RoleMask.Has(carddb.RoleNegate) || topCard.RoleMask.Has(carddb.RoleOmniNegate) ||
						topCard.Scores[carddb.IdxNegate] >= 0.5 || topCard.Scores[carddb.IdxOmniNegate] >= 0.5)
					if !topIsOppNegate && hasOwnNegateInChain(st, me, lookup) {
						return 0.4
					}
				}
			}
			// Decline Standby-Phase self-return to Extra Deck (e.g. Baronne de Fleur tag-out) while our boss/negate is live.
			if st != nil && st.Phase == protocol.PhaseStandby && isStandbyExtraDeckSelfReturn(cd, pr.Desc, lookup) {
				isBossOrNegate := cd != nil && (cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
					cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate) || cd.ATK >= 2800)
				if isBossOrNegate && (st.Turn <= 2 || hasBoardAdvantage(st, me, lookup)) {
					return 0.5
				}
			}
			if st != nil && oppMonsters == 0 && countSZone(st.Players[opp]) == 0 &&
				isEmptyBoardFieldDestructOrNegate(cd, pr.Desc, lookup) {
				return 0.5
			}
			if ir.Flags.Productive() || cd != nil && cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower|carddb.RoleGYResource) {
				return 7.0
			}
			return 4.5 - selfHarmActivationPenalty(cd, st, me, lookup)
		}
		return 2.5

	case *protocol.SelectOptionPrompt:
		if len(resp) < 4 {
			return 0
		}
		idx := int(binary.LittleEndian.Uint32(resp[:4]))
		if idx >= 0 && idx < len(pr.Options) {
			return scoreSelectOption(pr.Options[idx], pr.Options, me, opp, myMonsters, oppMonsters, st, lookup)
		}
		return 1.0

	case *protocol.SelectYesNoPrompt:
		if len(resp) < 4 {
			return 0
		}
		yes := int32(binary.LittleEndian.Uint32(resp[:4])) == 1
		return scoreSelectYesNo(yes, pr, me, opp, myMonsters, oppMonsters, st, lookup)

	case *protocol.SelectPositionPrompt:
		if len(resp) < 4 {
			return 0
		}
		pos := binary.LittleEndian.Uint32(resp[:4])
		cd := lookup.Get(pr.Code)
		atk, def := int32(1500), int32(1000)
		isKeyDisruptor := false
		if cd != nil {
			atk, def = cd.ATK, cd.DEF
			isKeyDisruptor = cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
				cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 ||
				cd.Scores[carddb.IdxFloodgate] >= 0.5
		}
		prot := lookup.Protection(pr.Code)
		wipeImmune := prot.Has(ProtUnaffected) || prot.Has(ProtEffectIndestructible)
		noBattleWindow := st != nil && st.TurnPlayer == me && (st.Turn == 1 || st.Phase == protocol.PhaseMain2)
		canPushDamage := st != nil && st.Turn >= 2 && st.TurnPlayer == me && st.Phase == protocol.PhaseMain1
		lethalInAttack := canPushDamage && atk > 0 && wouldUnlockLethalBySummon(st, me, atk, lookup)
		// On Turn 1 going first or Main Phase 2 (no Battle Phase remaining), prefer Defense Position
		// for non-immune monsters with solid DEF (>=1800, or workable DEF on <=2400 ATK utility monsters)
		// to dodge Lightning Storm without exposing high-ATK / low-DEF bosses (e.g. 2800/1000 Chixiao) to weak beaters.
		preferDefenseNoBattle := noBattleWindow && !wipeImmune &&
			(def >= 1800 || (def >= 1200 && atk <= 2400) || (def >= 1000 && atk <= 2200) || (isKeyDisruptor && def >= 800 && (atk <= 2200 || def >= 1800)))

		if pos == protocol.PosFaceUpAttack {
			if lethalInAttack {
				return 9.0 // Summon in Attack to complete lethal
			}
			if noBattleWindow {
				if preferDefenseNoBattle {
					return 3.2
				}
				if atk >= def {
					return 5.8
				}
				return 2.8
			}
			if atk >= def || (canPushDamage && (atk >= 1400 || (oppMonsters == 0 && atk >= 1000))) {
				return 6.5
			}
			return 3.0
		}
		if pos == protocol.PosFaceUpDefense {
			if lethalInAttack {
				return 2.5
			}
			if preferDefenseNoBattle || (noBattleWindow && def >= atk) {
				return 6.8
			}
			if def > atk {
				return 6.0
			}
			return 3.5
		}
		return 2.0

	case *protocol.SelectPlacePrompt:
		return scorePlaceSelection(pr, resp, me, st, lookup)

	case *protocol.SelectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			hint := uint64(0)
			if st != nil {
				hint = st.LastSelectHint[me]
			}
			if isMaterialOrSummonHint(hint) || hint == protocol.HintMsgAttackTarget {
				return -1000.0
			}
			return 0.5
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			hint := uint64(0)
			if st != nil {
				hint = st.LastSelectHint[me]
			}
			sc := 10.0
			allNegativeOwnField := cnt > 0
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				item := pr.Cards[idx]
				delta := scoreSelectItemDelta(item, me, opp, hint, st, lookup)
				sc += delta
				loc := uint32(item.Loc.Location)
				if (item.Loc.Controller&0x1) != me || (loc != protocol.LocationMZone && loc != protocol.LocationSZone) || delta >= 0 {
					allNegativeOwnField = false
				}
			}
			// On a cancelable removal/target prompt where the only chosen items are self-harming own field cards,
			// drop the +10.0 baseline so Cancel (0.5) beats spinning/banishing/destroying our own board.
			if pr.Cancelable && allNegativeOwnField && !isMaterialOrSummonHint(hint) {
				sc -= 10.0
			}
			return sc
		}

	case *protocol.SelectTributePrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			// Never abort a Tribute Summon or tribute cost already chosen from Idle/Chain.
			return -1000.0
		}
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			sc := 10.0
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.Cards) {
					continue
				}
				item := pr.Cards[idx]
				ctrl := item.Controller & 0x1
				if ctrl == opp {
					sc += 8.0 + opponentThreatValue(item.Code, ctrl, item.Location, item.Sequence, st, lookup)
				} else {
					sc -= ownSacrificeCost(item.Code, ctrl, item.Location, item.Sequence, protocol.HintMsgRelease, st, lookup)
				}
			}
			return sc
		}

	case *protocol.SelectSumPrompt:
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			hint := protocol.HintMsgSMaterial
			if st != nil && st.LastSelectHint[me] != 0 {
				hint = st.LastSelectHint[me]
			}
			sc := 10.0
			var totalSum uint32
			for _, m := range pr.MustCards {
				totalSum += minSumParam(m.SumParam)
			}
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx < 0 || idx >= len(pr.SelectCards) {
					continue
				}
				item := pr.SelectCards[idx]
				totalSum += minSumParam(item.SumParam)
				ctrl := item.Loc.Controller & 0x1
				if ctrl == opp {
					sc += 8.0 + opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup)
				} else {
					sc -= ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
				}
			}
			target := pr.TargetSum & 0xffff
			if totalSum > target {
				sc -= float64(totalSum-target) * 0.15
			}
			return sc
		}

	case *protocol.SelectUnselectCardPrompt:
		if len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == -1 {
			if pr.Finishable {
				return 1.0
			}
			// Never cancel an unfinishable SelectUnselectCard (e.g. Fusion/Link/Synchro material
			// selection inside aux.SelectUnselectGroup): cancelling bounces back to the parent
			// prompt (HINTMSG_SPSUMMON <-> HINTMSG_FMATERIAL) in an infinite loop.
			return -1000.0
		}
		if len(resp) >= 8 {
			idx := int(int32(binary.LittleEndian.Uint32(resp[4:8])))
			hint := uint64(0)
			if st != nil {
				hint = st.LastSelectHint[me]
			}
			if idx >= 0 && idx < len(pr.SelectCards) {
				return scoreSelectItemDelta(pr.SelectCards[idx], me, opp, hint, st, lookup)
			}
			uIdx := idx - len(pr.SelectCards)
			if uIdx >= 0 && uIdx < len(pr.UnselectCards) {
				// Undo is for dead ends. A legal forward step can have an
				// arbitrarily high cost when the last material is a boss.
				if len(pr.SelectCards) > 0 || pr.Finishable {
					return -2000
				}
				undo := scoreSelectItemDelta(pr.UnselectCards[uIdx], me, opp, hint, st, lookup)
				return -40.0 - 0.01*undo
			}
		}

	case *protocol.SortCardPrompt:
		return scoreSortCardResponse(pr, resp, st, lookup)
	}

	return 1.0
}

// Use the selected Lua effect for decisions that can spend our last LP,
// remove our own cards or negate our own chain. Unknown effects fall through
// to the usual text and role heuristics.
func unsafeActivation(ir carddb.EffectIR, st *state.BoardState, me uint8, oppMonsters int) bool {
	if st == nil {
		return false
	}
	if ir.LPCost > 0 && ir.LPCost >= st.Players[me].LP {
		return true
	}
	if ir.Flags.Has(carddb.IRMonsterOnly) && oppMonsters == 0 ||
		ir.Flags.Has(carddb.IRBackrowOnly) && countSZone(st.Players[1-me]) == 0 {
		return true
	}
	if ir.Flags.Has(carddb.IRChainNegate) && !ir.Flags.Has(carddb.IROpponentOnly) && len(st.CurrentChain) > 0 {
		top := st.CurrentChain[len(st.CurrentChain)-1]
		return top.Negated || top.Controller&1 == me
	}
	return false
}

func isAshableDeckTrigger(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	text := cd.LowerDesc()
	fromDeck := strings.Contains(text, "from your deck") || strings.Contains(text, "from the deck")
	if !fromDeck {
		return false
	}
	return cd.Scores[carddb.IdxStarter] >= 0.5 || strings.Contains(text, "add 1") || strings.Contains(text, "special summon")
}

func scorePlaceSelection(pr *protocol.SelectPlacePrompt, resp []byte, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	if pr == nil || len(resp) == 0 || len(resp)%3 != 0 {
		return 1.0
	}
	if pr.Type == protocol.MsgSelectDisfield {
		return scoreDisfieldSelection(resp, me, st, lookup)
	}
	me &= 0x1
	code := uint32(0)
	if st != nil {
		code = st.LastHintCardCode
	}
	cd := lookup.Get(code)
	isLink := cd != nil && (cd.Type&protocol.TypeLink) != 0
	needsEmptyMMZ := boardNeedsEmptyMMZ(me, st, lookup)
	// Check whether Extra Monster Zones (5 or 6) are selectable in this prompt.
	availSelfMZone := (^pr.Flag) & 0x7f
	emzOffered := (availSelfMZone & ((1 << 5) | (1 << 6))) != 0
	var score float64
	for off := 0; off+3 <= len(resp); off += 3 {
		player := resp[off] & 0x1
		location := resp[off+1]
		seq := int(resp[off+2])
		if player != me {
			continue
		}
		switch uint32(location) {
		case protocol.LocationSZone:
			if seq <= 4 {
				score += scoreBackrowColumnPlacement(me, seq, st)
			}
		case protocol.LocationMZone:
			if seq == 5 || seq == 6 {
				wantsEMZ := cd != nil && strings.Contains(cd.LowerDesc(), "extra monster zone")
				if isLink {
					score += scoreLinkExtraMonsterZone(seq, cd.LinkMarker, me, st)
				} else if wantsEMZ {
					score += 6.0
				} else {
					openMMZ := 0
					if st != nil {
						for z := 0; z < 5; z++ {
							if st.Players[me].MZone[z] == nil {
								openMMZ++
							}
						}
					}
					if st == nil || openMMZ <= 1 {
						score += 1.5
					} else {
						// Keep the Extra Monster Zone open for future Link Summons or EMZ-effect bosses
						// (e.g. Monk of the Tenyi, S:P Little Knight, Geomathmech Final Sigma) while clean MMZs exist.
						score += 0.2
					}
				}
				if needsEmptyMMZ {
					score += 8.0
				}
			} else if seq <= 4 {
				score += scoreMainMonsterZonePlacement(seq, me, cd, st, lookup)
				if needsEmptyMMZ && emzOffered {
					score -= 4.0
				}
			}
		}
	}
	return score
}

func isLingeringDrawHandtrap(code uint32) bool {
	switch code {
	case maxxC, fuwalos, purulia, meowls:
		return true
	}
	return false
}

func scoreBackrowColumnPlacement(me uint8, seq int, st *state.BoardState) float64 {
	if st == nil || seq < 0 || seq > 4 {
		return 0
	}
	opp := 1 - (me & 0x1)
	mirror := 4 - seq
	opponentSet := st.Players[opp].SZone[mirror]
	hasSetCard := opponentSet != nil && !isFaceUpFieldCard(opponentSet)
	columnCards := 0
	if st.Players[me].MZone[seq] != nil {
		columnCards++
	}
	if st.Players[me].SZone[seq] != nil {
		columnCards++
	}
	if st.Players[opp].MZone[mirror] != nil {
		columnCards++
	}
	if st.Players[opp].SZone[mirror] != nil {
		columnCards++
	}
	if hasSetCard || columnCards >= 2 {
		return -4.0
	}
	return 1.0 // prefer an uncontested column
}

func scoreLinkExtraMonsterZone(seq int, marker uint32, me uint8, st *state.BoardState) float64 {
	if seq != 5 && seq != 6 {
		return 0
	}
	openOwn := 0
	if st != nil {
		for _, zone := range linkOwnMZoneTargets(seq, marker) {
			if zone >= 0 && st.Players[me&0x1].MZone[zone] == nil {
				openOwn++
			}
		}
	}
	oppArrows := linkOpponentMZoneArrowCount(seq, marker)
	return 1.0 + float64(openOwn)*1.5 - float64(oppArrows)
}

func cardNeedsCenterMMZ(cd *carddb.CardRecord) bool {
	if cd == nil || cd.Desc == "" {
		return false
	}
	return strings.Contains(cd.LowerDesc(), "center main monster zone")
}

func boardHasCenterMMZSynergy(me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	p := &st.Players[me&0x1]
	for _, m := range p.MZone {
		if m != nil && isFaceUpFieldCard(m) && cardNeedsCenterMMZ(lookup.Get(m.Code)) {
			return true
		}
	}
	for _, s := range p.SZone {
		if s != nil && isFaceUpFieldCard(s) && cardNeedsCenterMMZ(lookup.Get(s.Code)) {
			return true
		}
	}
	for _, c := range p.Hand {
		if c.Code != 0 && cardNeedsCenterMMZ(lookup.Get(c.Code)) {
			return true
		}
	}
	for _, c := range p.Grave {
		if c.Code != 0 && cardNeedsCenterMMZ(lookup.Get(c.Code)) {
			return true
		}
	}
	return false
}

func scoreMainMonsterZonePlacement(seq int, me uint8, cd *carddb.CardRecord, st *state.BoardState, lookup *CardLookup) float64 {
	if st == nil || seq < 0 || seq > 4 {
		return 0
	}
	opp := 1 - (me & 0x1)
	mirror := 4 - seq
	opponentSet := st.Players[opp].SZone[mirror]
	score := 0.75 // open column without a set opposing backrow card
	if opponentSet != nil && !isFaceUpFieldCard(opponentSet) {
		score = -2.0 // keep a monster out of a likely Infinite Impermanence column
	}
	// Archetypes like Elfnote require monsters in the center Main Monster Zone (seq=2) to unlock effects.
	if cardNeedsCenterMMZ(cd) {
		if seq == 2 {
			score += 5.0
		} else {
			score -= 1.5
		}
	} else if seq == 2 && boardHasCenterMMZSynergy(me, st, lookup) {
		score += 2.5
	}
	// Avoid Relinquished Anima / Geonator Transverser columns directly facing an open or opponent-controlled EMZ
	// when other safe Main Monster Zones are available.
	if seq == 1 && st.Players[me&0x1].MZone[5] == nil {
		score -= 0.6
	} else if seq == 3 && st.Players[me&0x1].MZone[6] == nil {
		score -= 0.6
	}
	if oppLinkPointsToOwnMZone(seq, me, st, lookup) {
		score -= 1.2
	}
	if !ownLinkPointsToMZone(seq, me, st, lookup) {
		return score
	}
	score += 1.5
	openArrowZones, openUnpointedZones := 0, 0
	for zone := 0; zone < 5; zone++ {
		if st.Players[me&0x1].MZone[zone] != nil {
			continue
		}
		if ownLinkPointsToMZone(zone, me, st, lookup) {
			openArrowZones++
		} else {
			openUnpointedZones++
		}
	}
	if openArrowZones == 1 && openUnpointedZones > 0 {
		score -= 2.5 // preserve the last open Link-arrow zone when another zone is available
	}
	return score
}

func scoreDisfieldSelection(resp []byte, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	me &= 0x1
	opp := 1 - me
	oppUsesPendulum := false
	if st != nil && lookup != nil {
		op := &st.Players[opp]
		checkPend := func(code uint32) bool {
			cd := lookup.Get(code)
			return cd != nil && (cd.Type&protocol.TypePendulum) != 0
		}
		for _, c := range op.MZone {
			if c != nil && checkPend(c.Code) {
				oppUsesPendulum = true
				break
			}
		}
		if !oppUsesPendulum {
			for _, c := range op.SZone {
				if c != nil && checkPend(c.Code) {
					oppUsesPendulum = true
					break
				}
			}
		}
		if !oppUsesPendulum {
			for _, c := range op.Extra {
				if checkPend(c.Code) {
					oppUsesPendulum = true
					break
				}
			}
		}
		if !oppUsesPendulum {
			for _, c := range op.Grave {
				if checkPend(c.Code) {
					oppUsesPendulum = true
					break
				}
			}
		}
	}
	var score float64
	for off := 0; off+3 <= len(resp); off += 3 {
		player := resp[off] & 0x1
		location := uint32(resp[off+1])
		seq := int(resp[off+2])
		if player == me {
			score -= 6.0
			continue
		}
		score += 4.0 // locking an opponent zone is strongly preferred
		switch location {
		case protocol.LocationMZone:
			if seq >= 0 && seq <= 4 {
				score += 1.5
				if ownLinkPointsToMZone(seq, opp, st, lookup) {
					score += 3.0 // choke opponent's Link-arrow zone
				}
				if seq == 2 {
					score += 1.2 // center MMZ
				} else if seq == 1 || seq == 3 {
					score += 0.8 // EMZ-aligned zones
				}
			}
		case protocol.LocationSZone:
			if seq >= 0 && seq <= 4 {
				score += 1.0
				if oppUsesPendulum && (seq == 0 || seq == 4) {
					score += 4.0 // shut down opponent Pendulum scale zone
				} else if seq == 2 {
					score += 0.4
				}
			}
		}
	}
	return score
}

func oppLinkPointsToOwnMZone(target int, me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || target < 0 || target > 4 {
		return false
	}
	opp := 1 - (me & 0x1)
	// Opponent EMZ 5 sits above our seq 3; opponent EMZ 6 sits above our seq 1.
	for _, emz := range []int{5, 6} {
		link := st.Players[opp].MZone[emz]
		if link == nil || !isFaceUpFieldCard(link) {
			continue
		}
		cd := lookup.Get(link.Code)
		if cd == nil || (cd.Type&protocol.TypeLink) == 0 {
			continue
		}
		center := 3
		if emz == 6 {
			center = 1
		}
		// From opponent's perspective, TopLeft points to our center+1, Top to center, TopRight to center-1.
		if (cd.LinkMarker&linkMarkerTop) != 0 && target == center {
			return true
		}
		if (cd.LinkMarker&linkMarkerTopLeft) != 0 && target == center+1 {
			return true
		}
		if (cd.LinkMarker&linkMarkerTopRight) != 0 && target == center-1 {
			return true
		}
	}
	return false
}

func ownLinkPointsToMZone(target int, me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || target < 0 || target > 4 {
		return false
	}
	for seq, link := range st.Players[me&0x1].MZone {
		if link == nil || !isFaceUpFieldCard(link) {
			continue
		}
		cd := lookup.Get(link.Code)
		if cd == nil || (cd.Type&protocol.TypeLink) == 0 {
			continue
		}
		for _, zone := range linkOwnMZoneTargets(seq, cd.LinkMarker) {
			if zone == target {
				return true
			}
		}
	}
	return false
}

func linkOwnMZoneTargets(seq int, marker uint32) [3]int {
	zones := [3]int{-1, -1, -1}
	i := 0
	add := func(zone int) {
		if i < len(zones) {
			zones[i] = zone
			i++
		}
	}
	switch {
	case seq >= 0 && seq <= 4:
		if seq > 0 && marker&linkMarkerLeft != 0 {
			add(seq - 1)
		}
		if seq < 4 && marker&linkMarkerRight != 0 {
			add(seq + 1)
		}
	case seq == 5:
		if marker&linkMarkerBottomLeft != 0 {
			add(0)
		}
		if marker&linkMarkerBottom != 0 {
			add(1)
		}
		if marker&linkMarkerBottomRight != 0 {
			add(2)
		}
	case seq == 6:
		if marker&linkMarkerBottomLeft != 0 {
			add(2)
		}
		if marker&linkMarkerBottom != 0 {
			add(3)
		}
		if marker&linkMarkerBottomRight != 0 {
			add(4)
		}
	}
	return zones
}

func linkOpponentMZoneArrowCount(seq int, marker uint32) int {
	if seq != 5 && seq != 6 {
		return 0
	}
	count := 0
	for _, flag := range []uint32{linkMarkerTopLeft, linkMarkerTop, linkMarkerTopRight} {
		if marker&flag != 0 {
			count++
		}
	}
	return count
}

func isCostOrRemovalHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRelease,
		protocol.HintMsgDiscard,
		protocol.HintMsgDestroy,
		protocol.HintMsgRemove,
		protocol.HintMsgToGrave,
		protocol.HintMsgToDeck,
		protocol.HintMsgFMaterial,
		protocol.HintMsgSMaterial,
		protocol.HintMsgXMaterial,
		protocol.HintMsgRemoveXyz,
		protocol.HintMsgDesReplace,
		protocol.HintMsgConfirm,
		protocol.HintMsgTribute,
		protocol.HintMsgDeattachFrom,
		protocol.HintMsgLMaterial,
		protocol.HintMsgNegate,
		protocol.HintMsgRToGrave:
		return true
	default:
		return false
	}
}

func isMaterialOrSummonHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgFMaterial,
		protocol.HintMsgSMaterial,
		protocol.HintMsgXMaterial,
		protocol.HintMsgLMaterial,
		protocol.HintMsgRelease,
		protocol.HintMsgTribute,
		protocol.HintMsgSpSummon,
		protocol.HintMsgSummon,
		protocol.HintMsgToField:
		return true
	default:
		return false
	}
}

func isBeneficialHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRToHand,
		protocol.HintMsgAToHand,
		protocol.HintMsgSummon,
		protocol.HintMsgSpSummon,
		protocol.HintMsgSet,
		protocol.HintMsgFaceUp,
		protocol.HintMsgEquip,
		protocol.HintMsgControl,
		protocol.HintMsgFaceUpAttack,
		protocol.HintMsgFaceUpDefense,
		protocol.HintMsgToField:
		return true
	default:
		return false
	}
}

func isGYBoundHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgRemove,
		protocol.HintMsgToDeck,
		protocol.HintMsgConfirm:
		return false
	default:
		return true
	}
}

func cardRetentionValue(code uint32, con, loc uint8, seq uint32, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	atk := float64(0)
	cardType := uint32(0)
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		if m := st.Players[con&0x1].MZone[seq]; m != nil {
			if m.Attack > 0 {
				atk = float64(m.Attack)
			}
			cardType = m.Type
		}
	}
	if cd != nil {
		if atk == 0 && cd.ATK > 0 {
			atk = float64(cd.ATK)
		}
		if cardType == 0 {
			cardType = cd.Type
		}
	}
	ret := 0.5 + atk/1200.0
	if cd != nil {
		ret += cd.Scores[carddb.IdxOmniNegate]*5.0 +
			cd.Scores[carddb.IdxBossPayoff]*4.5 +
			cd.Scores[carddb.IdxStarter]*4.0 +
			cd.Scores[carddb.IdxHandTrap]*3.5 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxDrawPower]*3.0 +
			cd.Scores[carddb.IdxBoardBreaker]*2.5 +
			cd.Scores[carddb.IdxFloodgate]*2.5 +
			cd.Scores[carddb.IdxExtender]*2.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.0
		if cd.RoleMask == 0 && (cd.Type&protocol.TypeNormal) != 0 {
			ret *= 0.6
		}
	}
	if (cardType & protocol.TypeToken) != 0 {
		ret *= 0.25
	}
	return ret
}

func ownSacrificeCost(code uint32, con, loc uint8, seq uint32, hint uint64, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	ret := cardRetentionValue(code, con, loc, seq, st, lookup)
	cost := 4.0 + ret
	cardType := uint32(0)
	if cd != nil {
		cardType = cd.Type
	}
	var fieldCard *state.CardInstance
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		fieldCard = st.Players[con&0x1].MZone[seq]
		if fieldCard != nil && fieldCard.Type != 0 {
			cardType = fieldCard.Type
		}
	}

	isFieldBossOrDisruptor := uint32(loc) == protocol.LocationMZone && cd != nil &&
		(cd.ATK >= 2400 || cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
			cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxBossPayoff] >= 0.5 ||
			cd.Scores[carddb.IdxFloodgate] >= 0.5)

	switch {
	case (cardType & protocol.TypeToken) != 0:
		cost = 0.0
	case fieldCard != nil && wasAttackedThisTurn(st, con, seq):
		cost = 0.6
	case fieldCard != nil && (cardType&protocol.TypeXyz) != 0 && fieldCard.OverlayCount == 0:
		cost = 0.8
	case cd != nil && (cd.Type&protocol.TypeMonster) != 0 && (cd.Type&protocol.TypeNormal) != 0 && cd.RoleMask == 0:
		cost = 1.0
	case !isFieldBossOrDisruptor && cd != nil && isGYBoundHint(hint) && isLocationValidGYTrigger(cd, loc, hint):
		cost = 1.2 + 0.04*ret
	case !isFieldBossOrDisruptor && cd != nil && cd.Scores[carddb.IdxGYResource] >= 0.5 && isGYBoundHint(hint) &&
		(uint32(loc) != protocol.LocationHand || !hasRestrictedNonHandGYTriggerOnly(cd)):
		cost = 2.0 + 0.04*ret
	case isDuplicateActivatedCardInHand(code, con, loc, st):
		cost = 2.5
	}

	if (hint == protocol.HintMsgDiscard || (uint32(loc) == protocol.LocationHand && isCostOrRemovalHint(hint))) &&
		cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 {
		if isSoleUnactivatedStarterInHand(code, con, st, lookup) {
			cost += 12.0
		} else if st != nil && st.ActivatedThisTurn[code] == 0 && !st.NormalSummonedThisTurn[con&0x1] &&
			(cd.Type&protocol.TypeMonster) != 0 && (cd.Level&0xff) > 0 && (cd.Level&0xff) <= 4 {
			// Preserve an un-Normal-Summoned Level <= 4 starter (e.g. Swordsoul of Mo Ye) over an extender/brick.
			cost += 5.0
		}
	}
	if st != nil && cd != nil && uint32(loc) == protocol.LocationHand && isCostOrRemovalHint(hint) &&
		st.ActivatedThisTurn[code] == 0 && (cd.RoleMask.Has(carddb.RoleExtender) || cd.Scores[carddb.IdxExtender] >= .5) &&
		!isLocationValidGYTrigger(cd, loc, hint) && countMZone(st.Players[con&1]) < 5 {
		copies := 0
		for _, h := range st.Players[con&1].Hand {
			if h.Code == code {
				copies++
			}
		}
		if copies == 1 {
			cost += 4
		}
	}
	if fieldCard != nil && isLiveNegateBoss(fieldCard, st, lookup) {
		cost += 4.5
	}
	if protection := activeMonsterSacrificePenalty(code, con, loc, seq, st, lookup); protection > 0 {
		cost += protection
	}
	if lookup != nil && lookup.CardOverrides != nil {
		cost += lookup.CardOverrides.SacrificeDelta(code)
		if cost < 0 {
			cost = 0
		}
	}
	return cost
}

func wasAttackedThisTurn(st *state.BoardState, controller uint8, sequence uint32) bool {
	if st == nil || st.AttackedThisTurn == nil {
		return false
	}
	key := (uint32(controller&0x1) << 8) | sequence
	return st.AttackedThisTurn[key]
}

func isDuplicateActivatedCardInHand(code uint32, controller, location uint8, st *state.BoardState) bool {
	if st == nil || location != uint8(protocol.LocationHand) || code == 0 || st.ActivatedThisTurn[code] == 0 {
		return false
	}
	for _, card := range st.Players[controller&0x1].Hand {
		if card.Code == code {
			return true
		}
	}
	return false
}

func isSoleUnactivatedStarterInHand(code uint32, controller uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	count := 0
	for _, card := range st.Players[controller&0x1].Hand {
		cd := lookup.Get(card.Code)
		if cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && st.ActivatedThisTurn[card.Code] == 0 {
			count++
		}
	}
	cd := lookup.Get(code)
	return count == 1 && cd != nil && cd.Scores[carddb.IdxStarter] >= 0.5 && st.ActivatedThisTurn[code] == 0
}

func activeMonsterSacrificePenalty(code uint32, controller, location uint8, sequence uint32, st *state.BoardState, lookup *CardLookup) float64 {
	if st == nil || uint32(location) != protocol.LocationMZone || sequence >= 7 {
		return 0
	}
	monster := st.Players[controller&0x1].MZone[sequence]
	if monster == nil || (monster.Position&protocol.PosFaceUp) == 0 {
		return 0
	}
	card := lookup.Get(code)
	threat := protectedMonsterThreat(card)
	if threat == 0 || sacrificeAdvancesThreat(st, controller&0x1, sequence, threat, lookup) {
		return 0
	}
	penalty := 12.0 + 6.0*math.Min(threat, 1.0)
	return math.Min(penalty, 18.0)
}

func protectedMonsterThreat(card *carddb.CardRecord) float64 {
	if card == nil {
		return 0
	}
	threat := math.Max(card.Scores[carddb.IdxOmniNegate], card.Scores[carddb.IdxNegate])
	threat = math.Max(threat, card.Scores[carddb.IdxFloodgate])
	threat = math.Max(threat, card.Scores[carddb.IdxBossPayoff])
	threat = math.Max(threat, card.Scores[carddb.IdxQuickDisruption]*0.9)
	if threat == 0 && (card.RoleMask.Has(carddb.RoleOmniNegate) || card.RoleMask.Has(carddb.RoleNegate) || card.RoleMask.Has(carddb.RoleFloodgate) || card.RoleMask.Has(carddb.RoleBossPayoff) || card.RoleMask.Has(carddb.RoleQuickDisruption)) {
		threat = 0.75
	}
	return threat
}

func sacrificeAdvancesThreat(st *state.BoardState, player uint8, sequence uint32, protectedThreat float64, lookup *CardLookup) bool {
	if sequence < 7 {
		remaining := *st
		remaining.Players[player].MZone[sequence] = nil
		if hasClearBoardLethal(&remaining, player, lookup) {
			return true
		}
	}
	if len(st.CurrentChain) == 0 {
		return false
	}
	top := st.CurrentChain[len(st.CurrentChain)-1]
	if top.Controller&0x1 != player {
		return false
	}
	return protectedMonsterThreat(lookup.Get(top.Code)) >= protectedThreat+0.2
}

func isBoardBreaker(card *carddb.CardRecord) bool {
	return card != nil && (card.RoleMask.Has(carddb.RoleBoardBreaker) || card.Scores[carddb.IdxBoardBreaker] >= 0.5)
}

func hasOpponentDisruption(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	opp := 1 - (me & 0x1)
	for _, monster := range st.Players[opp].MZone {
		if monster == nil || (monster.Position&protocol.PosFaceUp) == 0 {
			continue
		}
		card := lookup.Get(monster.Code)
		if card != nil && (card.RoleMask.Has(carddb.RoleOmniNegate) || card.RoleMask.Has(carddb.RoleNegate) || card.RoleMask.Has(carddb.RoleQuickDisruption) ||
			card.Scores[carddb.IdxOmniNegate] >= 0.5 || card.Scores[carddb.IdxNegate] >= 0.5 || card.Scores[carddb.IdxQuickDisruption] >= 0.5) {
			return true
		}
	}
	setBackrow := 0
	for _, card := range st.Players[opp].SZone {
		if card != nil && (card.Position&protocol.PosFaceUp) == 0 {
			setBackrow++
		}
	}
	return setBackrow >= 2
}

func selfHarmActivationPenalty(card *carddb.CardRecord, st *state.BoardState, me uint8, lookup *CardLookup) float64 {
	if card == nil || st == nil || !hasBoardAdvantage(st, me, lookup) {
		return 0
	}
	// Never penalize combo starters, extenders, draw cards, GY floaters, searchers, or summon spells
	// just because their text mentions "destroy" or "banish" in a cost, trigger, or alternate effect.
	if card.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower|carddb.RoleGYResource) ||
		card.Scores[carddb.IdxStarter] >= 0.45 || card.Scores[carddb.IdxExtender] >= 0.45 || card.Scores[carddb.IdxDrawPower] >= 0.45 {
		return 0
	}
	if lookup != nil && lookup.MonsterEffects(card.ID).Has(EffSearchTutor|EffSummonSpell|EffTokenOrCounter) {
		return 0
	}
	text := strings.ToLower(card.Name + " " + card.Desc)
	isMassWipe := strings.Contains(text, "destroy all monsters") ||
		strings.Contains(text, "destroy all cards on the field") ||
		strings.Contains(text, "destroy all spells and traps") ||
		strings.Contains(text, "destroy all spell and trap") ||
		strings.Contains(text, "destroy as many monsters") ||
		strings.Contains(text, "banish all cards on the field") ||
		strings.Contains(text, "send all other cards on the field to the gy") ||
		strings.Contains(text, "raigeki") || strings.Contains(text, "dark hole") ||
		strings.Contains(text, "feather duster") || strings.Contains(text, "lightning storm") ||
		strings.Contains(text, "evenly matched") || strings.Contains(text, "torrential tribute")
	if !isMassWipe && !isBoardBreaker(card) {
		return 0
	}
	opp := 1 - (me & 0x1)
	oppMonsters := countMZone(st.Players[opp])
	oppBackrow := countSZone(st.Players[opp])
	needsMonsters := strings.Contains(text, "monster")
	needsBackrow := strings.Contains(text, "spell") || strings.Contains(text, "trap")
	switch {
	case needsMonsters && needsBackrow:
		if oppMonsters > 0 || oppBackrow > 0 {
			return 0
		}
	case needsMonsters:
		if oppMonsters > 0 {
			return 0
		}
	case needsBackrow:
		if oppBackrow > 0 {
			return 0
		}
	default:
		if oppMonsters > 0 || oppBackrow > 0 {
			return 0
		}
	}
	return 12.0
}

func hasBoardAdvantage(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	opp := 1 - (me & 0x1)
	boardValue := func(player uint8) float64 {
		value := 0.0
		for _, monster := range st.Players[player].MZone {
			if monster == nil {
				continue
			}
			value += 1.0 + float64(effectiveATK(monster, lookup))/6000.0
			if card := lookup.Get(monster.Code); card != nil {
				value += protectedMonsterThreat(card)
			}
		}
		for _, card := range st.Players[player].SZone {
			if card != nil {
				value += 0.75
			}
		}
		return value
	}
	return boardValue(me&0x1) > boardValue(opp)
}

func countMZone(ps state.PlayerState) int {
	n := 0
	for _, card := range ps.MZone {
		if card != nil {
			n++
		}
	}
	return n
}

func chokePointThreat(card *carddb.CardRecord, st *state.BoardState) float64 {
	threat := chainLinkThreat(card)
	if card == nil {
		return threat
	}
	isExtraDeck := (card.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
	if isExtraDeck {
		threat += 0.35
	}
	if card.Scores[carddb.IdxStarter] >= 0.5 {
		threat += 0.4
	}
	if st != nil && st.OppNormalSummoned {
		threat += 0.3
	}
	otherImpact := math.Max(card.Scores[carddb.IdxStarter], card.Scores[carddb.IdxExtender])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxBoardBreaker])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxBossPayoff])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxNegate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxOmniNegate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxFloodgate])
	otherImpact = math.Max(otherImpact, card.Scores[carddb.IdxQuickDisruption])
	if card.Scores[carddb.IdxDrawPower] >= 0.5 && otherImpact < 0.3 && !isExtraDeck {
		return math.Min(threat, 0.15)
	}
	return math.Min(threat, 2.5)
}

func isChainActivationNegate(cd *carddb.CardRecord, loc uint8, eff MonsterEffectMask, ir carddb.EffectIR) bool {
	if cd == nil {
		return false
	}
	if ir.Flags.Has(carddb.IRChainNegate) {
		return true
	}
	if ir.Flags.Productive() {
		return false
	}
	// Effects activating from GY or Banished are virtually always triggers/extenders/recyclers,
	// never chain-link negates against our own active effect.
	if uint32(loc) == protocol.LocationGrave || uint32(loc) == protocol.LocationRemoved {
		return false
	}
	if eff.Has(EffCounterNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.Scores[carddb.IdxOmniNegate] >= 0.5 {
		return true
	}
	text := cd.LowerDesc()
	// Exclude passive battle-only negation (e.g. Scareclaw Kashtira's "monster that battles").
	isBattleOnlyNegate := strings.Contains(text, "that battles") &&
		!strings.Contains(text, "negate the activation") &&
		!strings.Contains(text, "negate that effect") &&
		!strings.Contains(text, "negate the summon")
	if isBattleOnlyNegate {
		return false
	}
	if eff.Has(EffNegateMonster|EffNegateSpellTrap) || cd.RoleMask.Has(carddb.RoleNegate) || cd.Scores[carddb.IdxNegate] >= 0.5 {
		return true
	}
	// Hand-trap negates (e.g. Ash Blossom, Ghost Belle, Effect Veiler, Infinite Impermanence, Skull Meister)
	// explicitly state negate activation/effect/effects, unlike Maxx "C" or hand SS extenders.
	if cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5 {
		return strings.Contains(text, "negate that effect") ||
			strings.Contains(text, "negate the activation") ||
			strings.Contains(text, "negate its effects") ||
			strings.Contains(text, "negate the effects") ||
			strings.Contains(text, "negate the summon")
	}
	return false
}

func hasOwnNegateInChain(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil || len(st.CurrentChain) == 0 {
		return false
	}
	for _, link := range st.CurrentChain {
		if (link.Controller & 0x1) != (me & 0x1) {
			continue
		}
		cd := lookup.Get(link.Code)
		if cd == nil {
			continue
		}
		var eff MonsterEffectMask
		if lookup != nil {
			eff = lookup.MonsterEffects(link.Code)
		}
		if isChainActivationNegate(cd, link.Location, eff, cd.EffectFor(link.Desc, link.Location)) {
			return true
		}
	}
	return false
}

func opponentThreatValue(code uint32, con, loc uint8, seq uint32, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	atk := float64(0)
	if st != nil && uint32(loc) == protocol.LocationMZone && seq < 7 {
		if m := st.Players[con&0x1].MZone[seq]; m != nil && m.Attack > 0 {
			atk = float64(m.Attack)
		}
	}
	if atk == 0 && cd != nil && cd.ATK > 0 {
		atk = float64(cd.ATK)
	}
	val := 1.5 + atk/1500.0
	if cd != nil {
		val += cd.Scores[carddb.IdxOmniNegate]*7.5 +
			cd.Scores[carddb.IdxFloodgate]*6.5 +
			cd.Scores[carddb.IdxBossPayoff]*3.8 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.5 +
			cd.Scores[carddb.IdxStarter]*2.0 +
			cd.Scores[carddb.IdxExtender]*1.2
		if uint32(loc) == protocol.LocationGrave {
			val += cd.Scores[carddb.IdxGYResource] * 2.5
		}
	}
	if (uint32(loc) & protocol.LocationOnField) != 0 {
		val *= 1.4
		if isActiveFloodgate(code, cd, con, loc, seq, st) {
			val += 12.0
		}
		if lookup != nil {
			eff := lookup.MonsterEffects(code)
			if eff.Has(EffSummonLock | EffMacroRedirect | EffFloodgateST) {
				val += 7.5
			}
			if lookup.Protection(code).Has(ProtActivationLock) {
				val += 6.0
			}
			if eff.Has(EffBoardProtectST) {
				val += 4.5
			}
			if eff.Has(EffFaceDownBanish) {
				val += 4.0
			}
			if eff.Has(EffControlSteal | EffSTZonePlaceOrEquip) {
				val += 3.5
			}
			if eff.Has(EffHandRip) {
				val += 3.0
			}
			if eff.Has(EffNegateMonster | EffNegateSpellTrap | EffCounterNegate) {
				val += 2.5
			}
			if cd != nil && strings.Contains(cd.LowerDesc(), "you win the duel") {
				val += 10.0
			}
			if eff.Has(EffBurnOrTax) && st != nil && st.Players[1-(con&0x1)].LP > 0 && st.Players[1-(con&0x1)].LP <= 2500 {
				val += 4.0
			}
		}
	}
	if lookup != nil && lookup.CardOverrides != nil {
		val += lookup.CardOverrides.ThreatDelta(code)
	}
	return val
}

func isActiveFloodgate(code uint32, cd *carddb.CardRecord, con, loc uint8, seq uint32, st *state.BoardState) bool {
	var fieldCard *state.CardInstance
	if st != nil {
		switch uint32(loc) {
		case protocol.LocationMZone:
			if seq < 7 {
				fieldCard = st.Players[con&0x1].MZone[seq]
			}
		case protocol.LocationSZone:
			if seq < 8 {
				fieldCard = st.Players[con&0x1].SZone[seq]
			}
		}
	}
	if !isFaceUpFieldCard(fieldCard) {
		return false
	}
	if cd != nil && (cd.RoleMask.Has(carddb.RoleFloodgate) || cd.Scores[carddb.IdxFloodgate] >= 0.5) {
		return true
	}
	switch code {
	case 82732705, // Skill Drain
		53334471, // Gozen Match
		90846359, // Rivalry of Warlords
		24207889, // There Can Be Only One
		30241314, // Macro Cosmos
		58921041, // Anti-Spell Fragrance
		81674782: // Dimensional Fissure
		return true
	default:
		return false
	}
}

func cardAcquireValue(cd *carddb.CardRecord, loc uint8, hint uint64) float64 {
	if cd == nil {
		return 1.5
	}
	atk := float64(0)
	if cd.ATK > 0 {
		atk = float64(cd.ATK)
	}
	switch hint {
	case protocol.HintMsgSpSummon, protocol.HintMsgSummon, protocol.HintMsgToField,
		protocol.HintMsgFaceUp, protocol.HintMsgFaceUpAttack, protocol.HintMsgFaceUpDefense:
		val := 1.5 +
			cd.Scores[carddb.IdxOmniNegate]*4.5 +
			cd.Scores[carddb.IdxBossPayoff]*4.0 +
			cd.Scores[carddb.IdxStarter]*3.2 +
			cd.Scores[carddb.IdxFloodgate]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.5 +
			cd.Scores[carddb.IdxNegate]*2.5 +
			atk/1200.0
		// Boost chain-summon Extra Deck extenders (e.g. Albion the Branded Dragon, Lubellion the Searing Dragon,
		// Tearlaments Kitkallos) that immediately Fusion/Special Summon another payoff monster on summon.
		if (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0 {
			low := cd.LowerDesc()
			if strings.Contains(low, "if this card is fusion summoned: you can") && strings.Contains(low, "fusion summon") {
				val += 4.5
			} else if (strings.Contains(low, "if this card is synchro summoned: you can") || strings.Contains(low, "if this card is xyz summoned: you can")) &&
				strings.Contains(low, "special summon") && strings.Contains(low, "from your") {
				val += 2.5
			}
		}
		return val
	case protocol.HintMsgSet:
		return 1.5 +
			cd.Scores[carddb.IdxOmniNegate]*3.5 +
			cd.Scores[carddb.IdxNegate]*3.0 +
			cd.Scores[carddb.IdxFloodgate]*3.0 +
			cd.Scores[carddb.IdxQuickDisruption]*2.5 +
			cd.Scores[carddb.IdxStarter]*2.0 +
			cd.Scores[carddb.IdxBoardBreaker]*2.0
	default:
		val := 1.5 +
			cd.Scores[carddb.IdxStarter]*4.0 +
			cd.Scores[carddb.IdxDrawPower]*3.5 +
			cd.Scores[carddb.IdxOmniNegate]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.8 +
			cd.Scores[carddb.IdxBossPayoff]*2.8 +
			cd.Scores[carddb.IdxHandTrap]*2.5 +
			cd.Scores[carddb.IdxBoardBreaker]*2.2 +
			cd.Scores[carddb.IdxNegate]*2.0 +
			atk/1500.0
		if uint32(loc) == protocol.LocationGrave {
			val += cd.Scores[carddb.IdxBossPayoff] * 0.8
		}
		// Boost high-impact Deck-Fusion / Deck-Summon power spells (e.g. Branded Fusion, Shaddoll Fusion).
		if (cd.Type & protocol.TypeSpell) != 0 {
			low := cd.LowerDesc()
			if strings.Contains(low, "fusion summon") && strings.Contains(low, "deck") {
				val += 2.6
			} else if strings.Contains(low, "special summon") && strings.Contains(low, "from your deck") && !strings.Contains(low, "discard 1 card") {
				val += 1.2
			}
		}
		return val
	}
}

func scoreSelectItemDelta(item protocol.SelectCardItem, me, opp uint8, hint uint64, st *state.BoardState, lookup *CardLookup) float64 {
	ctrl := item.Loc.Controller & 0x1
	// The server redacts even public opponent IDs in selection prompts.
	// Resolve only visible field slots, leaving hidden targets anonymous.
	if st != nil && item.Code == 0 && ctrl == opp {
		var c *state.CardInstance
		i := item.Loc.Sequence
		switch uint32(item.Loc.Location) {
		case protocol.LocationMZone:
			if i < 7 {
				c = st.Players[ctrl].MZone[i]
			}
		case protocol.LocationSZone:
			if i < 8 {
				c = st.Players[ctrl].SZone[i]
			}
		}
		if isFaceUpFieldCard(c) {
			item.Code = c.Code
		}
	}
	if sc, ok := controlTarget(item, me, hint, st, lookup); ok {
		return sc
	}
	var resolvingOwnEff MonsterEffectMask
	var resolvingOwnCard *carddb.CardRecord
	var resolvingOwnCode uint32
	if st != nil && lookup != nil {
		rl := st.ResolvingLink()
		if rl == nil && len(st.CurrentChain) > 0 {
			rl = &st.CurrentChain[len(st.CurrentChain)-1]
		}
		if rl != nil && (rl.Controller&0x1) == me {
			resolvingOwnCode = rl.Code
			resolvingOwnEff = lookup.MonsterEffects(rl.Code)
			resolvingOwnCard = lookup.Get(rl.Code)
		}
	}
	isResolvingRemoval := resolvingOwnEff.Has(EffNonDestructRemoval|EffBackrowRemoval|EffControlSteal|EffFlipOrStatDebuff|EffGYDisruption|EffTributeOppRemove) ||
		(resolvingOwnCard != nil && resolvingOwnCard.RoleMask.Has(carddb.RoleBoardBreaker|carddb.RoleQuickDisruption))

	if ctrl == opp {
		if hint == protocol.HintMsgAttackTarget {
			return scoreBattleTarget(item, me, st, lookup)
		}
		targetPen := opponentProtectionPenalty(item.Code, hint, lookup)
		if st != nil && (hint == protocol.HintMsgDestroy || hint == protocol.HintMsgRemove || hint == protocol.HintMsgTarget && isResolvingRemoval) {
			if uint32(item.Loc.Location) == protocol.LocationSZone && transientBackrow(lookup.Get(item.Code)) {
				for _, link := range st.CurrentChain {
					if link.Controller&1 == opp && link.Location == item.Loc.Location && link.Sequence == item.Loc.Sequence && link.Code == item.Code {
						targetPen += 15
						break
					}
				}
			}
			if uint32(item.Loc.Location) == protocol.LocationMZone && item.Loc.Sequence < 7 && incomingLethal(st, me, lookup) {
				after := *st
				after.Players[opp].MZone[item.Loc.Sequence] = nil
				if !incomingLethal(&after, me, lookup) {
					targetPen -= 25
				}
			}
		}
		if lookup != nil && lookup.CardOverrides != nil {
			targetPen += lookup.CardOverrides.TargetPenalty(item.Code)
		}
		bonus := 0.0
		if isResolvingRemoval {
			bonus = 3.0
		}
		// When resolving Called by the Grave (24224830) or a GY disruption (Bystial / D.D. Crow / Belle-style banish)
		// against an active opponent chain, overwhelmingly prioritize banishing the exact monster whose unnegated
		// effect is currently on the chain (e.g. Maxx "C", Ash Blossom, Effect Veiler, or GY trigger)!
		if uint32(item.Loc.Location) == protocol.LocationGrave && st != nil && item.Code != 0 &&
			(resolvingOwnCode == 24224830 || resolvingOwnEff.Has(EffGYDisruption)) &&
			oppChainHasActiveCode(st.CurrentChain, opp, item.Code) {
			bonus += 30.0
		}
		return 6.0 + bonus + opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup) - targetPen
	}
	// Deck-to-GY / Deck-to-Banish (Foolish Burial, Albion, Saronir, Reinoheart, Gold Sarcophagus):
	// choosing a card from YOUR OWN DECK to send to GY or banish is a beneficial tutor, NOT a sacrifice cost!
	if uint32(item.Loc.Location) == protocol.LocationDeck &&
		(hint == protocol.HintMsgToGrave || hint == protocol.HintMsgRToGrave || hint == protocol.HintMsgRemove) {
		return scoreDeckDumpTarget(lookup.Get(item.Code), hint, st, lookup)
	}
	onOwnField := uint32(item.Loc.Location) == protocol.LocationMZone || uint32(item.Loc.Location) == protocol.LocationSZone
	if st != nil && uint32(item.Loc.Location) == protocol.LocationGrave && (hint == protocol.HintMsgRemove || hint == protocol.HintMsgTarget && resolvingOwnCode == whiteBinder) && liveBanishRevival(lookup.Get(item.Code), st, me) {
		return 14
	}
	if isCostOrRemovalHint(hint) {
		sc := -ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
		if hint == protocol.HintMsgLMaterial && st != nil && uint32(item.Loc.Location) == protocol.LocationMZone {
			cd := lookup.Get(st.LastHintCardCode)
			if plan := projectLink(st, me, cd, lookup); plan.known && plan.materials&(1<<item.Loc.Sequence) != 0 {
				sc += 4
			}
			if st.LastHintCardCode == whiteBinder && liveBanishRevival(lookup.Get(item.Code), st, me) {
				sc += 4
			}
		}
		if onOwnField && isResolvingRemoval {
			sc -= 6.0
			if resolvingOwnCode != 0 && item.Code == resolvingOwnCode {
				sc -= 6.0 // Never spin/banish/destroy the resolving removal monster itself
			}
		}
		return sc
	}
	if isBeneficialHint(hint) {
		cd := lookup.Get(item.Code)
		val := cardAcquireValue(cd, item.Loc.Location, hint)
		if hint == protocol.HintMsgAToHand || hint == protocol.HintMsgRToHand {
			val += searchDuplicateHOPTPenalty(item.Code, me, st, lookup)
			val += searchHandPlayabilityDelta(cd, me, st, lookup)
		} else if hint == protocol.HintMsgSpSummon && st != nil && st.ActivatedThisTurn[item.Code] > 0 {
			// Avoid summoning a duplicate Fusion/Extra extender whose HOPT on-summon effect was already
			// spent this turn (e.g. Albion summoning a 2nd Lubellion instead of Mirrorjade / Sanctifire).
			if lookup.IsHardOncePerTurn(item.Code) ||
				(lookup.Get(item.Code) != nil && strings.Contains(lookup.Get(item.Code).LowerDesc(), "you can only use")) {
				val -= 6.5
			}
		}
		if cd != nil && (cd.Type&protocol.TypeField) != 0 && st != nil {
			if existing := st.Players[me].SZone[5]; existing != nil && isFaceUpFieldCard(existing) && existing.Code == cd.ID {
				val -= 8.0 // Prefer placing/searching a different Field Spell (e.g. Mignon over already-active Acroquey)
			}
		}
		return val
	}
	// When resolving our own removal link (even under generic HINTMSG_TARGET or hint==0),
	// never target our own field cards (e.g. Knightmare Unicorn spinning itself or BLS banishing itself).
	if isResolvingRemoval && onOwnField {
		sc := -ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, protocol.HintMsgDestroy, st, lookup) - 6.0
		if resolvingOwnCode != 0 && item.Code == resolvingOwnCode {
			sc -= 6.0
		}
		return sc
	}
	switch uint32(item.Loc.Location) {
	case protocol.LocationHand:
		return -ownSacrificeCost(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, hint, st, lookup)
	case protocol.LocationDeck, protocol.LocationGrave, protocol.LocationExtra, protocol.LocationRemoved:
		cd := lookup.Get(item.Code)
		acq := cardAcquireValue(cd, item.Loc.Location, hint)
		if resolvingOwnEff.Has(EffSearchTutor|EffSummonSpell) || (resolvingOwnCard != nil && resolvingOwnCard.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender)) {
			acq += 1.5
		}
		if uint32(item.Loc.Location) == protocol.LocationDeck &&
			(resolvingOwnEff.Has(EffSearchTutor) || strings.Contains(strings.ToLower(lookup.LookupOptionText(hint)), "hand")) {
			acq += searchDuplicateHOPTPenalty(item.Code, me, st, lookup)
			acq += searchHandPlayabilityDelta(cd, me, st, lookup)
		}
		if cd != nil && (cd.Type&protocol.TypeField) != 0 && st != nil {
			if existing := st.Players[me].SZone[5]; existing != nil && isFaceUpFieldCard(existing) && existing.Code == cd.ID {
				acq -= 8.0 // Prefer placing a distinct Field Spell (e.g. Yummy★Snatchy placing Mignon when Acroquey is already active)
			}
		}
		return acq
	default:
		return cardAcquireValue(lookup.Get(item.Code), item.Loc.Location, hint) * 0.5
	}
}

func opponentProtectionPenalty(code uint32, hint uint64, lookup *CardLookup) float64 {
	protection := lookup.Protection(code)
	if protection == 0 {
		return 0
	}
	penalty := 0.0
	if isEffectRemovalHint(hint) {
		if protection.Has(ProtUntargetable) {
			penalty += 14.0
		}
		if protection.Has(ProtUnaffected) {
			penalty += 14.0
		}
	}
	if hint == protocol.HintMsgDestroy {
		if protection.Has(ProtEffectIndestructible) && !protection.Has(ProtUnaffected) {
			penalty += 12.0
		}
		if protection.Has(ProtGYFloater) {
			penalty += 5.0
		}
	}
	return penalty
}

func isEffectRemovalHint(hint uint64) bool {
	switch hint {
	case protocol.HintMsgDestroy, protocol.HintMsgRemove, protocol.HintMsgToGrave,
		protocol.HintMsgToDeck, protocol.HintMsgRToHand, protocol.HintMsgAToHand,
		protocol.HintMsgTarget:
		return true
	default:
		return false
	}
}

func scoreBattleTarget(item protocol.SelectCardItem, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	ctrl := item.Loc.Controller & 0x1
	threat := opponentThreatValue(item.Code, ctrl, item.Loc.Location, item.Loc.Sequence, st, lookup)
	if st == nil || uint32(item.Loc.Location) != protocol.LocationMZone || item.Loc.Sequence >= 7 {
		return 6.0 + threat
	}
	defCard := st.Players[ctrl].MZone[item.Loc.Sequence]
	position := item.Loc.Position
	if defCard != nil {
		position = defCard.Position
	}
	faceDown := (position&protocol.PosFaceDown) != 0 || (position&protocol.PosFaceUp) == 0 && (defCard == nil || !defCard.Public)
	def := battleDefender{
		seq:           int(item.Loc.Sequence),
		shield:        hasEquip(st, ctrl, item.Loc.Sequence, moonMirrorShield),
		code:          item.Code,
		faceDown:      faceDown,
		isAttack:      !faceDown && (position&protocol.PosFaceUpAttack) != 0,
		prot:          lookup.Protection(item.Code),
		reflectDamage: !faceDown && (lookup.Protection(item.Code).Has(ProtReflectBattleDamage) || sideHasBattleReflectBackrow(st, ctrl, item.Code, lookup)),
		value:         threat,
		critical:      isCriticalBattleTarget(lookup.Get(item.Code)),
	}
	if defCard != nil {
		def.atk = effectiveATK(defCard, lookup)
		def.def = effectiveDEF(defCard, lookup)
	} else if cd := lookup.Get(item.Code); cd != nil {
		def.atk, def.def = cd.ATK, cd.DEF
	}
	if faceDown && def.def <= 0 {
		def.def = faceDownDefenseEstimate
	}

	if hasEquip(st, ctrl, item.Loc.Sequence, powerOfGuardians) {
		def.atk += 500
		def.def += 500
		def.prot |= ProtBattleIndestructible
	}
	best := math.Inf(-1)
	if st.ActiveAttackerSeq >= 0 && st.ActiveAttackerSeq < 7 {
		if a, ok := attackerAt(st, me, uint8(st.ActiveAttackerSeq), 0, lookup); ok {
			if out := evaluateBattleOutcome(a, def); out.valid {
				return 7.0 + out.scoreContribution + math.Min(threat, 10.0)*0.15
			}
			return 5.0 + math.Min(threat, 8.0)*0.1
		}
	}
	for seq, monster := range st.Players[me].MZone {
		if monster == nil || monster.Position&protocol.PosFaceUpAttack == 0 || wasAttackedThisTurn(st, me, uint32(seq)) {
			continue
		}
		if a, ok := attackerAt(st, me, uint8(seq), 0, lookup); ok {
			if out := evaluateBattleOutcome(a, def); out.valid && out.scoreContribution > best {
				best = out.scoreContribution
			}
		}
	}
	if math.IsInf(best, -1) {
		return 5.0 + math.Min(threat, 8.0)*0.1
	}
	return 7.0 + best + math.Min(threat, 10.0)*0.15
}

func chainLinkThreat(cd *carddb.CardRecord) float64 {
	if cd == nil {
		return 0.55
	}
	weights := []float64{
		cd.Scores[carddb.IdxBoardBreaker] * 1.20,
		cd.Scores[carddb.IdxDrawPower] * 1.15,
		cd.Scores[carddb.IdxStarter] * 1.10,
		cd.Scores[carddb.IdxOmniNegate] * 1.05,
		cd.Scores[carddb.IdxBossPayoff] * 0.95,
		cd.Scores[carddb.IdxFloodgate] * 0.90,
		cd.Scores[carddb.IdxExtender] * 0.75,
		cd.Scores[carddb.IdxNegate] * 0.65,
		cd.Scores[carddb.IdxQuickDisruption] * 0.55,
	}
	maxW := 0.0
	sumW := 0.0
	for _, w := range weights {
		if w > maxW {
			maxW = w
		}
		sumW += w
	}
	threat := maxW + 0.20*(sumW-maxW)

	low := cd.LowerDesc()
	if (cd.Type & protocol.TypeMonster) != 0 {
		if cd.ATK > 0 {
			threat += math.Min(float64(cd.ATK)/8000.0, 0.45)
		}
		if (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0 {
			threat += 0.25
		}
	} else {
		if (cd.Type & protocol.TypeCounter) != 0 {
			threat += 0.45
		}
		if (cd.Type&protocol.TypeRitual) != 0 && (cd.Type&protocol.TypeSpell) != 0 {
			threat += 0.55
		}
		if (cd.Type&protocol.TypeTrap) != 0 && strings.Contains(low, "special summon this card") {
			threat += 0.50
		}
		if strings.Contains(low, "inflict") && strings.Contains(low, "damage") &&
			(strings.Contains(low, "for each") || strings.Contains(low, "equal to") || strings.Contains(low, "1000") || strings.Contains(low, "2000")) {
			threat += 0.45
		}
		if threat == 0 && (cd.Type&(protocol.TypeContinuous|protocol.TypeField)) != 0 {
			threat = 0.30
		} else if threat == 0 {
			threat = 0.10
		}
	}

	if threat > 1.8 {
		threat = 1.8
	}
	return threat
}

func minSumParam(op uint32) uint32 {
	o1 := op & 0xffff
	o2 := op >> 16
	if o2 != 0 && (o1 == 0 || o2 < o1) {
		return o2
	}
	return o1
}

func effectiveATK(c *state.CardInstance, lookup *CardLookup) int32 {
	if c == nil {
		return 0
	}
	if c.Attack > 0 {
		return c.Attack
	}
	if cd := lookup.Get(c.Code); cd != nil && cd.ATK > 0 {
		return cd.ATK
	}
	return 0
}

func effectiveDEF(c *state.CardInstance, lookup *CardLookup) int32 {
	if c == nil {
		return 0
	}
	if c.Defense > 0 {
		return c.Defense
	}
	if cd := lookup.Get(c.Code); cd != nil && cd.DEF > 0 {
		return cd.DEF
	}
	return 0
}

func canAttackWhileInDefense(c *state.CardInstance, lookup *CardLookup) bool {
	if c == nil || (c.Position&protocol.PosFaceUpDefense) == 0 || lookup == nil {
		return false
	}
	cd := lookup.Get(c.Code)
	if cd == nil || cd.Desc == "" {
		return false
	}
	return strings.Contains(cd.LowerDesc(), "can attack while in face-up defense position")
}

// effectiveAttackStat returns the stat used for damage calculation when c attacks
// (applying DEF for face-up Defense Position monsters like Scareclaw Kashtira / Superheavy Samurai).
func effectiveAttackStat(c *state.CardInstance, lookup *CardLookup) int32 {
	if c == nil {
		return 0
	}
	if canAttackWhileInDefense(c, lookup) {
		if cd := lookup.Get(c.Code); cd != nil && strings.Contains(cd.LowerDesc(), "apply its def for damage calculation") {
			return effectiveDEF(c, lookup)
		}
	}
	return effectiveATK(c, lookup)
}

func countSZone(ps state.PlayerState) int {
	n := 0
	for _, s := range ps.SZone {
		if s != nil {
			n++
		}
	}
	return n
}

// hasClearBoardLethal reports whether me's face-up Attack monsters have guaranteed lethal damage
// through opp's visible Monster Zone blockers (conservatively returning false if opp has face-down
// or unknown monsters).
func isOTKCloser(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	if cd.ATK >= 2800 {
		return true
	}
	return hasBattleDamageEffect(cd)
}

func hasBattleDamageEffect(cd *carddb.CardRecord) bool {
	text := cd.LowerDesc()
	return strings.Contains(text, "second attack") ||
		strings.Contains(text, "attack twice") ||
		strings.Contains(text, "attack all") ||
		strings.Contains(text, "double any battle damage") ||
		strings.Contains(text, "piercing battle damage") ||
		strings.Contains(text, "atk becomes double") ||
		strings.Contains(text, "gains atk equal to") ||
		(strings.Contains(text, "attack directly") && cd.ATK >= 2000) ||
		(strings.Contains(text, "inflict damage") && cd.ATK >= 2000)
}

func hasLiveMainPhaseCombo(pr *protocol.SelectIdleCmdPrompt, lookup *CardLookup) bool {
	if pr == nil {
		return false
	}
	if len(pr.SpSummonable) > 0 {
		return true
	}
	for _, s := range pr.Summonable {
		cd := lookup.Get(s.Code)
		if cd == nil {
			return true
		}
		isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
		if !isPureHT || cd.ATK > 1000 {
			return true
		}
	}
	for _, a := range pr.Activatables {
		cd := lookup.Get(a.Code)
		if cd == nil {
			continue
		}
		if cd.Scores[carddb.IdxStarter] >= 0.5 || cd.Scores[carddb.IdxExtender] >= 0.5 || cd.Scores[carddb.IdxDrawPower] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender|carddb.RoleDrawPower) {
			return true
		}
	}
	return false
}

func wouldUnlockLethalByAttack(st *state.BoardState, me uint8, seq int, lookup *CardLookup) bool {
	if st == nil || seq < 0 || seq >= 7 {
		return false
	}
	me &= 0x1
	m := st.Players[me].MZone[seq]
	if m == nil || (m.Position&protocol.PosDefense) == 0 {
		return false
	}
	cloned := *st
	mCopy := *m
	mCopy.Position = protocol.PosFaceUpAttack
	cloned.Players[me].MZone[seq] = &mCopy
	return hasClearBoardLethal(&cloned, me, lookup)
}

func wouldUnlockLethalBySummon(st *state.BoardState, me uint8, atk int32, lookup *CardLookup) bool {
	if st == nil || atk <= 0 {
		return false
	}
	me &= 0x1
	if hasClearBoardLethal(st, me, lookup) {
		return false
	}
	cloned := *st
	slot := -1
	for i := 0; i < 5; i++ {
		if cloned.Players[me].MZone[i] == nil {
			slot = i
			break
		}
	}
	if slot < 0 {
		return false
	}
	cloned.Players[me].MZone[slot] = &state.CardInstance{Attack: atk, Position: protocol.PosFaceUpAttack, Public: true}
	return hasClearBoardLethal(&cloned, me, lookup)
}

func hasClearBoardLethal(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	me &= 0x1
	opp := 1 - me
	oppLP := st.Players[opp].LP
	if oppLP <= 0 {
		return false // Never skip MP1 if LP is 0 due to desync or cannot-lose-LP effect
	}
	if hasBattleEquip(st) {
		// ATK can change with the chosen target. A single sorted list of
		// printed ATK values cannot tell whether this board has lethal.
		for _, m := range st.Players[opp].MZone {
			if m != nil && !isFaceUpFieldCard(m) {
				return false
			}
		}
		bp := &protocol.SelectBattleCmdPrompt{PlayerID: me}
		for i, m := range st.Players[me].MZone {
			if m != nil && ((m.Position&protocol.PosFaceUpAttack) != 0 || canAttackWhileInDefense(m, lookup)) && !wasAttackedThisTurn(st, me, uint32(i)) {
				bp.Attackables = append(bp.Attackables, protocol.AttackableCard{Code: m.Code, Controller: me, Location: uint8(protocol.LocationMZone), Sequence: uint8(i)})
			}
		}
		return SolveBattlePhase(st, me, bp, lookup).Lethal
	}

	type lethalAttacker struct {
		atk          int32
		piercing     bool
		directAttack bool
		noDamage     bool
	}
	attackers := make([]lethalAttacker, 0, 7)
	for seq, m := range st.Players[me].MZone {
		if m == nil || ((m.Position&protocol.PosFaceUpAttack) == 0 && !canAttackWhileInDefense(m, lookup)) {
			continue
		}
		if st.AttackedThisTurn != nil && st.AttackedThisTurn[(uint32(me)<<8)|uint32(seq)] {
			continue
		}
		if atk := effectiveAttackStat(m, lookup); atk > 0 {
			cd := lookup.Get(m.Code)
			prot := CardProtections(cd)
			if lookup != nil {
				prot |= lookup.Protection(m.Code)
			}
			attackers = append(attackers, lethalAttacker{
				atk:          atk,
				piercing:     hasPiercingBattleDamage(cd),
				directAttack: cd != nil && strings.Contains(cd.LowerDesc(), "can attack directly"),
				noDamage:     prot.Has(ProtOpponentNoBattleDamage),
			})
		}
	}
	if len(attackers) == 0 {
		return false
	}
	sort.Slice(attackers, func(i, j int) bool { return attackers[i].atk < attackers[j].atk })

	type blocker struct {
		stat           int32
		isAttack       bool
		indestructible bool
	}
	blockers := make([]blocker, 0, 7)
	anyIndestructible := false
	for _, m := range st.Players[opp].MZone {
		if m == nil {
			continue
		}
		// Conservatively treat face-down or unknown opponent monsters as potential battle threats.
		if (m.Position&protocol.PosFaceDown) != 0 || (m.Position&protocol.PosFaceUp) == 0 || (!m.Public && m.Code == 0) {
			return false
		}
		prot := CardProtections(lookup.Get(m.Code))
		if lookup != nil {
			prot |= lookup.Protection(m.Code)
		}
		if prot.Has(ProtReflectBattleDamage) || sideHasBattleReflectBackrow(st, opp, m.Code, lookup) {
			return false
		}
		ind := prot.Has(ProtBattleIndestructible)
		if ind {
			anyIndestructible = true
		}
		if (m.Position & protocol.PosFaceUpAttack) != 0 {
			blockers = append(blockers, blocker{stat: effectiveATK(m, lookup), isAttack: true, indestructible: ind})
		} else {
			blockers = append(blockers, blocker{stat: effectiveDEF(m, lookup), isAttack: false, indestructible: ind})
		}
	}

	// Check A: Greedy full blocker clear (assign lowest-ATK attacker that beats each blocker) + direct attacks.
	if !anyIndestructible {
		sort.Slice(blockers, func(i, j int) bool {
			if blockers[i].stat != blockers[j].stat {
				return blockers[i].stat > blockers[j].stat
			}
			// Defense blockers require strict '>' so assign them before equal-stat Attack blockers.
			return !blockers[i].isAttack && blockers[j].isAttack
		})

		used := make([]bool, len(attackers))
		var totalDmg int64
		clearedAll := true
		for _, b := range blockers {
			chosen := -1
			for i, a := range attackers {
				if !used[i] && a.atk > b.stat {
					chosen = i
					break
				}
			}
			if chosen < 0 && b.isAttack && b.stat > 0 {
				for i, a := range attackers {
					if !used[i] && a.atk == b.stat {
						chosen = i
						break
					}
				}
			}
			if chosen < 0 {
				clearedAll = false
				break
			}
			used[chosen] = true
			if !attackers[chosen].noDamage && (b.isAttack || attackers[chosen].piercing) {
				totalDmg += int64(attackers[chosen].atk - b.stat)
			}
		}
		if clearedAll {
			for i, a := range attackers {
				if !used[i] && !a.noDamage {
					totalDmg += int64(a.atk)
				}
			}
			if totalDmg >= int64(oppLP) {
				return true
			}
		}
	}

	// Check B: Lethal battle overflow on Attack-position (or piercing vs Defense) blockers, plus direct-attackers.
	atkBlockers := make([]int32, 0, len(blockers))
	defBlockers := make([]int32, 0, len(blockers))
	for _, b := range blockers {
		if b.isAttack {
			atkBlockers = append(atkBlockers, b.stat)
		} else {
			defBlockers = append(defBlockers, b.stat)
		}
	}
	if len(atkBlockers) > 0 || len(defBlockers) > 0 {
		sort.Slice(atkBlockers, func(i, j int) bool { return atkBlockers[i] < atkBlockers[j] })
		sort.Slice(defBlockers, func(i, j int) bool { return defBlockers[i] < defBlockers[j] })
		var overflowDmg int64
		biAtk, biDef := 0, 0
		for ai := len(attackers) - 1; ai >= 0; ai-- {
			if attackers[ai].noDamage {
				continue
			}
			bestHit := int32(0)
			useDef := false
			useDirect := false
			if attackers[ai].directAttack {
				bestHit = attackers[ai].atk
				useDirect = true
			}
			if biAtk < len(atkBlockers) && attackers[ai].atk > atkBlockers[biAtk] {
				if d := attackers[ai].atk - atkBlockers[biAtk]; d > bestHit {
					bestHit = d
					useDirect = false
				}
			}
			if attackers[ai].piercing && biDef < len(defBlockers) && attackers[ai].atk > defBlockers[biDef] {
				if d := attackers[ai].atk - defBlockers[biDef]; d > bestHit {
					bestHit = d
					useDef = true
					useDirect = false
				}
			}
			if bestHit <= 0 {
				continue
			}
			overflowDmg += int64(bestHit)
			if !useDirect {
				if useDef {
					biDef++
				} else {
					biAtk++
				}
			}
		}
		if overflowDmg >= int64(oppLP) {
			return true
		}
	}

	return false
}

func allOppMonstersTrapImmune(st *state.BoardState, opp uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	seen := 0
	for _, m := range st.Players[opp&0x1].MZone {
		if m == nil || m.Code == 0 || !isFaceUpFieldCard(m) {
			continue
		}
		seen++
		cd := lookup.Get(m.Code)
		prot := CardProtections(cd) | lookup.Protection(m.Code)
		if !prot.Has(ProtTrapImmune) && !prot.Has(ProtUnaffected) {
			return false
		}
	}
	return seen > 0
}

func hasSpellInGY(ps state.PlayerState, lookup *CardLookup) bool {
	for _, g := range ps.Grave {
		if g.Code == 0 {
			continue
		}
		if (g.Type & protocol.TypeSpell) != 0 {
			return true
		}
		if cd := lookup.Get(g.Code); cd != nil && (cd.Type&protocol.TypeSpell) != 0 {
			return true
		}
	}
	return false
}

func cardNeedsEmptyMMZ(cd *carddb.CardRecord) bool {
	if cd == nil || cd.Desc == "" {
		return false
	}
	low := cd.LowerDesc()
	return strings.Contains(low, "no monsters in your main monster zone") ||
		strings.Contains(low, "control no monsters in your main monster zone")
}

func boardNeedsEmptyMMZ(me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	p := &st.Players[me&0x1]
	for _, c := range p.Hand {
		if c.Code != 0 && cardNeedsEmptyMMZ(lookup.Get(c.Code)) {
			return true
		}
	}
	for _, s := range p.SZone {
		if s != nil && s.Code != 0 && cardNeedsEmptyMMZ(lookup.Get(s.Code)) {
			return true
		}
	}
	for _, g := range p.Grave {
		if g.Code != 0 && cardNeedsEmptyMMZ(lookup.Get(g.Code)) {
			return true
		}
	}
	return false
}

func sideHasBattleReflectBackrow(st *state.BoardState, player uint8, monCode uint32, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	for _, s := range st.Players[player&0x1].SZone {
		if s == nil || s.Code == 0 || !isFaceUpFieldCard(s) {
			continue
		}
		if lookup.Protection(s.Code).Has(ProtReflectBattleDamage) {
			// Continuous Spell/Trap reflecting battle damage (e.g. Nightmare Pain for Yubel monsters).
			if scd := lookup.Get(s.Code); scd != nil {
				low := scd.LowerDesc()
				if strings.Contains(low, "\"yubel\"") {
					if mcd := lookup.Get(monCode); mcd != nil && strings.Contains(mcd.LowerName(), "yubel") {
						return true
					}
					continue
				}
			}
			return true
		}
	}
	return false
}

func hasLiveReflectAttacker(st *state.BoardState, me, opp uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	oppHasHighStat := false
	for _, om := range st.Players[opp&0x1].MZone {
		if om == nil || !isFaceUpFieldCard(om) {
			continue
		}
		if (om.Position&protocol.PosFaceUpAttack) != 0 && effectiveATK(om, lookup) > 0 {
			oppHasHighStat = true
			break
		}
		if (om.Position&protocol.PosDefense) != 0 && effectiveDEF(om, lookup) > 0 {
			oppHasHighStat = true
			break
		}
	}
	if !oppHasHighStat {
		return false
	}
	for seq, m := range st.Players[me&0x1].MZone {
		if m == nil || (m.Position&protocol.PosFaceUpAttack) == 0 || wasAttackedThisTurn(st, me, uint32(seq)) {
			continue
		}
		if lookup.Protection(m.Code).Has(ProtReflectBattleDamage) || sideHasBattleReflectBackrow(st, me, m.Code, lookup) {
			return true
		}
	}
	return false
}

// LookupOptionText resolves a YGOPro/EDOPro string ID (system ID or card str1..str16) into text.
func (l *CardLookup) LookupOptionText(desc uint64) string {
	switch desc {
	case 573, 1190:
		return "Add to hand"
	case 574, 1191:
		return "Send to GY"
	case 1152:
		return "Special Summon"
	case 1153:
		return "Set"
	case 1192:
		return "Banish"
	case 1160:
		return "Activate"
	}
	if l == nil || desc == 0 {
		return ""
	}
	// EDOPro 64-bit aux.Stringid(code, idx): (code << 20) | idx
	if desc >= (1 << 20) {
		code := uint32(desc >> 20)
		idx := int(desc & 0xfffff)
		if idx >= 0 && idx < 16 {
			if cd := l.Get(code); cd != nil && cd.Strings[idx] != "" {
				return cd.Strings[idx]
			}
		}
	}
	// Classic YGOPro aux.Stringid(code, idx): (code << 4) | idx
	if desc >= 16 {
		code := uint32(desc >> 4)
		idx := int(desc & 0xf)
		if idx >= 0 && idx < 16 {
			if cd := l.Get(code); cd != nil && cd.Strings[idx] != "" {
				return cd.Strings[idx]
			}
		}
	}
	return ""
}

func cardFromOptionDesc(desc uint64, l *CardLookup) *carddb.CardRecord {
	if l == nil || desc < 16 {
		return nil
	}
	if desc >= (1 << 20) {
		code := uint32(desc >> 20)
		idx := int(desc & 0xfffff)
		if idx >= 0 && idx < 16 {
			if cd := l.Get(code); cd != nil {
				return cd
			}
		}
	}
	code := uint32(desc >> 4)
	idx := int(desc & 0xf)
	if idx >= 0 && idx < 16 {
		if cd := l.Get(code); cd != nil {
			return cd
		}
	}
	return nil
}

// selectOptionNegatesSpecialSummon detects ToHandOrElse prompts (such as Heavenly Dragon Circle)
// where choosing "Special Summon" negates the monster's effects while our Normal Summon is still
// available this turn — making "Add to hand" strictly better for Normal-Summonable starters.
func selectOptionNegatesSpecialSummon(opt uint64, allOpts []uint64, me uint8, st *state.BoardState, lookup *CardLookup) bool {
	if lookup == nil || len(allOpts) < 2 {
		return false
	}
	if st != nil && (st.TurnPlayer != me || st.NormalSummonedThisTurn[me&0x1]) {
		return false
	}
	hasAdd := false
	hasSS := false
	ssOptNegates := false
	for _, o := range allOpts {
		ot := strings.ToLower(lookup.LookupOptionText(o))
		if strings.Contains(ot, "add to hand") || strings.Contains(ot, "search") {
			hasAdd = true
		}
		if strings.Contains(ot, "special summon") {
			hasSS = true
			if strings.Contains(ot, "negate its effects") || strings.Contains(ot, "effects are negated") {
				ssOptNegates = true
			}
		}
	}
	if !hasAdd || !hasSS {
		return false
	}
	cd := cardFromOptionDesc(opt, lookup)
	if cd == nil {
		for _, o := range allOpts {
			if cd = cardFromOptionDesc(o, lookup); cd != nil {
				break
			}
		}
	}
	if cd == nil && st != nil {
		if link := st.ResolvingLink(); link != nil && link.Code != 0 {
			cd = lookup.Get(link.Code)
		} else if n := len(st.CurrentChain); n > 0 && st.CurrentChain[n-1].Code != 0 {
			cd = lookup.Get(st.CurrentChain[n-1].Code)
		}
	}
	if cd != nil {
		ld := cd.LowerDesc()
		if strings.Contains(ld, "cannot be normal summoned") {
			return false
		}
		if strings.Contains(ld, "but negate its effects") || strings.Contains(ld, "its effects are negated") {
			return true
		}
	}
	return ssOptNegates
}

func scoreSelectOption(opt uint64, allOpts []uint64, me, opp uint8, myMonsters, oppMonsters int, st *state.BoardState, lookup *CardLookup) float64 {
	if sc, ok := controlOption(opt, me, st, lookup); ok {
		return sc
	}
	txt := strings.ToLower(lookup.LookupOptionText(opt))
	if txt == "" {
		return 1.0
	}
	negatedSSChoice := selectOptionNegatesSpecialSummon(opt, allOpts, me, st, lookup)
	oppBackrow := 0
	if st != nil {
		oppBackrow = countSZone(st.Players[opp])
	}
	sc := 1.5
	switch {
	case strings.Contains(txt, "fusion summon") || strings.Contains(txt, "synchro summon") ||
		strings.Contains(txt, "xyz summon") || strings.Contains(txt, "link summon"):
		sc = 5.5
	case strings.Contains(txt, "special summon"):
		if negatedSSChoice {
			sc = 1.8
		} else if myMonsters < 5 {
			sc = 4.2
			if myMonsters == 0 {
				sc += 1.0
			}
		} else {
			sc = 0.5
		}
	case strings.Contains(txt, "draw"):
		sc = 4.0
	case strings.Contains(txt, "add to hand") || strings.Contains(txt, "search"):
		if negatedSSChoice {
			sc = 5.6
		} else {
			sc = 3.0
			if myMonsters >= 2 {
				sc += 0.6
			}
		}
	case strings.Contains(txt, "send to gy") || strings.Contains(txt, "send to the gy"):
		sc = 2.0
		// When choosing "Add to hand" vs "Send to GY" (e.g. Tearlaments Kitkallos), sending a card
		// that triggers on being sent to the GY (Fusion/search trigger) is strictly stronger!
		if st != nil && st.TurnPlayer == me && st.LastHintCardCode != 0 {
			if hcd := lookup.Get(st.LastHintCardCode); hcd != nil && isExplicitGYOrDiscardTrigger(hcd) {
				sc = 4.6
			}
		}
	case strings.Contains(txt, "set"):
		sc = 2.6
		if st != nil && st.Phase == protocol.PhaseEnd && countSZone(st.Players[me]) < 5 {
			// Setting a Quick-Play Spell / Trap directly during End Phase (e.g. Albion -> Branded in Red)
			// makes it immediately live on the opponent's turn.
			sc = 4.4
		}
	case strings.Contains(txt, "destroy") || strings.Contains(txt, "banish") || strings.Contains(txt, "negate"):
		if oppMonsters > 0 || oppBackrow > 0 {
			sc = 4.0
		} else {
			sc = -1.5
		}
	case strings.Contains(txt, "return"):
		if st != nil && hasBoardAdvantage(st, me, lookup) {
			sc = 0.2
		} else {
			sc = 2.0
		}
	}
	return sc
}

func scoreSelectYesNo(yes bool, pr *protocol.SelectYesNoPrompt, me, opp uint8, myMonsters, oppMonsters int, st *state.BoardState, lookup *CardLookup) (score float64) {
	var cd *carddb.CardRecord
	var txt string
	if lookup != nil && pr != nil {
		txt = strings.ToLower(lookup.LookupOptionText(pr.Desc))
		cd = cardFromOptionDesc(pr.Desc, lookup)
		if yes && cd != nil {
			ir := cd.EffectFor(pr.Desc, 0)
			if unsafeActivation(ir, st, me, oppMonsters) {
				return 0.2
			}
			if ir.LPCost > 0 {
				defer func() { score -= activationRisk(ir, st, me, lookup) }()
			}
		}
		if cd == nil && st != nil {
			if link := st.ResolvingLink(); link != nil && link.Code != 0 {
				cd = lookup.Get(link.Code)
			}
		}
	}
	oppBackrow := 0
	myBackrow := 0
	if st != nil {
		oppBackrow = countSZone(st.Players[opp])
		myBackrow = countSZone(st.Players[me])
	}
	// Guard 1: Standby Phase Extra Deck self-return (e.g. Baronne tag-out) while our boss/negate is live.
	if st != nil && st.Phase == protocol.PhaseStandby && pr != nil && isStandbyExtraDeckSelfReturn(cd, pr.Desc, lookup) {
		isBossOrNegate := cd != nil && (cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleOmniNegate|carddb.RoleNegate) || cd.ATK >= 2800)
		if isBossOrNegate && (st.Turn <= 2 || hasBoardAdvantage(st, me, lookup)) {
			if yes {
				return 0.5
			}
			return 4.0
		}
	}
	// Guard 2: Empty opponent board field removal/negate/banish — decline to avoid self-destruction.
	if st != nil && oppMonsters == 0 && oppBackrow == 0 && pr != nil {
		isEmptyDestruct := isEmptyBoardFieldDestructOrNegate(cd, pr.Desc, lookup)
		isNonFieldResource := false
		if !isEmptyDestruct && txt != "" && !strings.Contains(txt, "opponent") && !strings.Contains(txt, "you control") {
			isNonFieldResource = strings.Contains(txt, "deck") || strings.Contains(txt, "hand") ||
				strings.Contains(txt, "gy") || strings.Contains(txt, "graveyard") || strings.Contains(txt, "extra")
			if !isNonFieldResource && cd != nil {
				low := cd.LowerDesc()
				// Proactive Deck/Hand/GY banish or send effects (e.g. Maliss in Underground, Gold Sarcophagus)
				// are never empty-board field self-destruction when the card text does not reference the field.
				if (strings.Contains(low, "from your deck") || strings.Contains(low, "from your hand") ||
					strings.Contains(low, "from your gy") || strings.Contains(low, "from deck") ||
					strings.Contains(low, "hand, deck, or gy") || strings.Contains(low, "deck or gy")) &&
					!strings.Contains(low, "on the field") {
					isNonFieldResource = true
				}
			}
			if !isNonFieldResource {
				isEmptyDestruct = strings.Contains(txt, "destroy") || strings.Contains(txt, "banish") || strings.Contains(txt, "negate")
			}
		}
		if isEmptyDestruct {
			if yes {
				return 1.0
			}
			return 4.5
		}
		if isNonFieldResource && cd != nil && (cd.RoleMask.Has(carddb.RoleStarter|carddb.RoleExtender) || cd.Scores[carddb.IdxStarter] >= 0.5) {
			if yes {
				return 5.5
			}
			return 2.0
		}
	}
	if txt != "" {
		switch {
		case strings.Contains(txt, "fusion summon") || strings.Contains(txt, "synchro summon") ||
			strings.Contains(txt, "xyz summon") || strings.Contains(txt, "link summon"):
			if yes {
				return 6.0
			}
			return 2.0
		case strings.Contains(txt, "special summon"):
			if myMonsters < 5 {
				if yes {
					return 5.5
				}
				return 2.0
			}
			if yes {
				return 1.5
			}
			return 3.5
		case strings.Contains(txt, "draw") || strings.Contains(txt, "add to hand") || strings.Contains(txt, "search") ||
			strings.Contains(txt, "inflict") || strings.Contains(txt, "double"):
			if yes {
				return 5.5
			}
			return 2.0
		case strings.Contains(txt, "set"):
			if myBackrow < 5 {
				if yes {
					return 4.8
				}
				return 2.2
			}
		case strings.Contains(txt, "pay"):
			if st != nil && st.Players[me].LP > 0 && st.Players[me].LP <= 2000 && !hasClearBoardLethal(st, me, lookup) {
				if yes {
					return 2.2
				}
				return 3.6
			}
		case strings.Contains(txt, "return") && !strings.Contains(txt, "opponent"):
			if st != nil && hasBoardAdvantage(st, me, lookup) {
				if yes {
					return 1.8
				}
				return 3.5
			}
		}
	}
	if yes {
		return 4.0 - selfHarmActivationPenalty(cd, st, me, lookup)
	}
	return 3.0
}

func isLingerDrawHandTrap(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	if !cd.RoleMask.Has(carddb.RoleHandTrap) && cd.Scores[carddb.IdxHandTrap] < 0.5 {
		return false
	}
	if cd.RoleMask.Has(carddb.RoleDrawPower) || cd.Scores[carddb.IdxDrawPower] >= 0.5 {
		return true
	}
	low := cd.LowerDesc()
	return strings.Contains(low, "each time your opponent special summons") ||
		strings.Contains(low, "when your opponent special summons")
}

func isEmptyBoardFieldDestructOrNegate(cd *carddb.CardRecord, desc uint64, lookup *CardLookup) bool {
	if cd == nil {
		return false
	}
	optTxt := strings.ToLower(lookup.LookupOptionText(desc))
	low := cd.LowerDesc()
	// Never suppress self-destruction combo archetypes (Unchained, Yubel, Fire King, Memento, Scrap, True King).
	if strings.Contains(low, "card you control") || strings.Contains(low, "cards you control") ||
		strings.Contains(low, "monster you control") || strings.Contains(low, "monsters you control") ||
		strings.Contains(low, "you control; destroy") || strings.Contains(low, "in your hand or face-up field") {
		return false
	}
	if optTxt == "destroy" || optTxt == "negate" || optTxt == "banish" ||
		strings.Contains(optTxt, "destroy 1 card") || strings.Contains(optTxt, "negate") ||
		strings.Contains(optTxt, "banish 1") || strings.Contains(optTxt, "return 1") || strings.Contains(optTxt, "shuffle") {
		if strings.Contains(low, "target 1 card on the field; destroy it") ||
			strings.Contains(low, "target 1 face-up card on the field; negate its effects") ||
			strings.Contains(low, "target 1 other face-up card on the field; negate its effects") ||
			strings.Contains(low, "target 1 other effect monster on the field; negate its effects") ||
			strings.Contains(low, "target 1 effect monster on the field; negate its effects") ||
			strings.Contains(low, "target 1 monster on the field; destroy it") ||
			strings.Contains(low, "target 1 monster on the field; banish it") ||
			strings.Contains(low, "target 1 card on the field; banish it") ||
			strings.Contains(low, "target 1 card on the field; shuffle it into the deck") ||
			strings.Contains(low, "target 1 card on the field; return it to the deck") ||
			strings.Contains(low, "destroy 1 card on the field") {
			return true
		}
	}
	if strings.HasPrefix(optTxt, "exca") && strings.Contains(low, "return cards your opponent controls to the hand") {
		return true
	}
	// Fallback when desc string is generic/0: check unambiguous single-target field removal/negate text
	// (e.g. Knightmare Unicorn, BLS Envoy of the Beginning, Baronne de Fleur).
	if strings.Contains(low, "target 1 face-up card on the field; negate its effects") &&
		strings.Contains(low, "sent to the gy") {
		return true
	}
	if strings.Contains(low, "once per turn: you can target 1 card on the field; destroy it") ||
		strings.Contains(low, "target 1 card on the field; shuffle it into the deck") ||
		strings.Contains(low, "target 1 monster on the field; banish it") {
		return true
	}
	return false
}

func isEmptyMonsterBoardSelfNegate(cd *carddb.CardRecord, desc uint64, lookup *CardLookup) bool {
	if cd == nil {
		return false
	}
	optTxt := strings.ToLower(lookup.LookupOptionText(desc))
	if !strings.Contains(optTxt, "negate") {
		return false
	}
	low := cd.LowerDesc()
	return strings.Contains(low, "target 1 other effect monster on the field; negate its effects") ||
		strings.Contains(low, "target 1 effect monster on the field; negate its effects") ||
		strings.Contains(low, "target 1 face-up monster on the field; negate its effects")
}

func isStandbyExtraDeckSelfReturn(cd *carddb.CardRecord, desc uint64, lookup *CardLookup) bool {
	if cd == nil {
		return false
	}
	low := cd.LowerDesc()
	if strings.Contains(low, "during the standby phase") &&
		(strings.Contains(low, "return this card to the extra deck") || strings.Contains(low, "return it to the extra deck")) {
		return true
	}
	optTxt := strings.ToLower(lookup.LookupOptionText(desc))
	return strings.Contains(optTxt, "return") && strings.Contains(low, "extra deck")
}

func isExplicitGYOrDiscardTrigger(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	low := cd.LowerDesc()
	return strings.Contains(low, "if this card is sent to the gy") ||
		strings.Contains(low, "if this card is discarded") ||
		strings.Contains(low, "if this card is sent to the graveyard") ||
		strings.Contains(low, "you can banish this card from your gy")
}

func scoreDeckDumpTarget(cd *carddb.CardRecord, hint uint64, st *state.BoardState, lookup *CardLookup) float64 {
	if cd == nil {
		return 1.0
	}
	low := cd.LowerDesc()
	sc := 1.0 + cd.Scores[carddb.IdxGYResource]*5.0
	if hint == protocol.HintMsgRemove {
		if cd.Analysis.Flags.Has(carddb.IRBanishTrigger) || strings.Contains(low, "if this card is banished") {
			sc += 6.5
		}
		if cd.EffectFor(0, uint8(protocol.LocationRemoved)).Flags.Has(carddb.IRSpecialSummon) || strings.Contains(low, "special summon") && strings.Contains(low, "banished") {
			sc += 2.5
		}
	} else {
		// Only reward "sent to the GY" triggers that actually fire when sent from the Deck
		// (exclude "sent from the field to the GY" / "sent from the hand to the GY" like Area Zero).
		fromFieldOrHandOnly := strings.Contains(low, "sent from the field to the gy") ||
			strings.Contains(low, "sent from the hand to the gy") ||
			strings.Contains(low, "from your field to the gy")
		if !fromFieldOrHandOnly &&
			(cd.Analysis.Flags.Has(carddb.IRGraveTrigger) || strings.Contains(low, "if this card is sent to the gy") || strings.Contains(low, "if this card is sent to the graveyard")) {
			sc += 5.5
		}
		if strings.Contains(low, "you can banish this card from your gy") {
			sc += 3.5
		}
		if strings.Contains(low, "during the end phase, if this card is in the gy") {
			sc += 3.0
		}
		if strings.Contains(low, "fusion summon") && strings.Contains(low, "gy") {
			sc += 2.5
		}
		if (cd.Type & protocol.TypeSpell) != 0 {
			// High-value archetype Spells (e.g. Engage!, Branded Fusion) are prime GY targets for recursion (Kagari/Retribution).
			sc += cd.Scores[carddb.IdxStarter]*2.5 + cd.Scores[carddb.IdxDrawPower]*2.5
		}
	}
	sc += cd.Scores[carddb.IdxStarter]*1.8 + cd.Scores[carddb.IdxExtender]*1.5 + cd.Scores[carddb.IdxDrawPower]*1.5
	if st != nil && st.ActivatedThisTurn[cd.ID] > 0 && lookup.IsHardOncePerTurn(cd.ID) {
		sc -= 4.0
	}
	return sc
}

func searchDuplicateHOPTPenalty(code uint32, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	if st == nil || code == 0 {
		return 0
	}
	cd := lookup.Get(code)
	isHOPT := lookup.IsHardOncePerTurn(code)
	if !isHOPT && cd != nil {
		low := cd.LowerDesc()
		isHOPT = strings.Contains(low, "you can only use") || strings.Contains(low, "you can only activate 1")
	}
	if !isHOPT {
		return 0
	}
	pen := 0.0
	if st.ActivatedThisTurn[code] > 0 {
		pen -= 5.5
	}
	for _, h := range st.Players[me&0x1].Hand {
		if h.Code == code {
			pen -= 3.0
			break
		}
	}
	return pen
}

type turnSummonLock struct {
	extraAllowedTypes uint32 // non-zero bitmask of allowed Extra Deck types (Fusion/Synchro/Xyz/Link)
	rank4XyzOnly      bool   // extra deck restricted to Rank 4 Xyz
	allowedRaces      uint64 // non-zero bitmask of allowed monster races
	allowedAttrs      uint32 // non-zero bitmask of allowed monster attributes
	raceExtraOnly     bool
	attrExtraOnly     bool
}

func (l turnSummonLock) isEmpty() bool {
	return l.extraAllowedTypes == 0 && !l.rank4XyzOnly && l.allowedRaces == 0 && l.allowedAttrs == 0
}

func (l turnSummonLock) allows(cd *carddb.CardRecord) bool {
	if cd == nil || (cd.Type&protocol.TypeMonster) == 0 {
		return true
	}
	isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
	if l.extraAllowedTypes != 0 && isExtra {
		if (cd.Type & l.extraAllowedTypes) == 0 {
			return false
		}
	}
	if l.rank4XyzOnly && isExtra {
		if (cd.Type&protocol.TypeXyz) == 0 || (cd.Level&0xff) != 4 {
			return false
		}
	}
	if l.allowedRaces != 0 && (!l.raceExtraOnly || isExtra) {
		if cd.Race != 0 && (cd.Race&l.allowedRaces) == 0 {
			return false
		}
	}
	if l.allowedAttrs != 0 && (!l.attrExtraOnly || isExtra) {
		if cd.Attribute != 0 && (cd.Attribute&l.allowedAttrs) == 0 {
			return false
		}
	}
	return true
}

func activeTurnSummonLocks(st *state.BoardState, lookup *CardLookup) turnSummonLock {
	var lock turnSummonLock
	if st == nil || lookup == nil || len(st.ActivatedThisTurn) == 0 {
		return lock
	}
	intersectType := func(mask uint32) {
		if lock.extraAllowedTypes == 0 {
			lock.extraAllowedTypes = mask
		} else {
			lock.extraAllowedTypes &= mask
		}
	}
	intersectRace := func(mask uint64, extraOnly bool) {
		if lock.allowedRaces == 0 {
			lock.allowedRaces = mask
			lock.raceExtraOnly = extraOnly
		} else {
			lock.allowedRaces &= mask
			if !extraOnly {
				lock.raceExtraOnly = false
			}
		}
	}
	intersectAttr := func(mask uint32, extraOnly bool) {
		if lock.allowedAttrs == 0 {
			lock.allowedAttrs = mask
			lock.attrExtraOnly = extraOnly
		} else {
			lock.allowedAttrs &= mask
			if !extraOnly {
				lock.attrExtraOnly = false
			}
		}
	}

	type racePattern struct {
		phrase string
		bit    uint64
	}
	racePatterns := []racePattern{
		{"except warrior monsters", 0x1},
		{"except spellcaster monsters", 0x2},
		{"except fairy monsters", 0x4},
		{"except fiend monsters", 0x8},
		{"except zombie monsters", 0x10},
		{"except machine monsters", 0x20},
		{"except aqua monsters", 0x40},
		{"except pyro monsters", 0x80},
		{"except rock monsters", 0x100},
		{"except winged beast monsters", 0x200},
		{"except plant monsters", 0x400},
		{"except insect monsters", 0x800},
		{"except thunder monsters", 0x1000},
		{"except dragon monsters", 0x2000},
		{"except beast-warrior monsters", 0x8000},
		{"except beast monsters", 0x4000},
		{"except dinosaur monsters", 0x10000},
		{"except fish monsters", 0x20000},
		{"except sea serpent monsters", 0x40000},
		{"except reptile monsters", 0x80000},
		{"except psychic monsters", 0x100000},
		{"except wyrm monsters", 0x800000},
		{"except cyberse monsters", 0x1000000},
		{"except illusion monsters", 0x2000000},
	}
	type attrPattern struct {
		phrase string
		bit    uint32
	}
	attrPatterns := []attrPattern{
		{"except earth monsters", 0x1},
		{"except water monsters", 0x2},
		{"except fire monsters", 0x4},
		{"except wind monsters", 0x8},
		{"except light monsters", 0x10},
		{"except dark monsters", 0x20},
	}

	for code, cnt := range st.ActivatedThisTurn {
		if cnt <= 0 {
			continue
		}
		cd := lookup.Get(code)
		if cd == nil {
			continue
		}
		// The same card can have a free on-summon effect and a restricting
		// banished effect. Only carry the latter into a shadow duel if used.
		hasLuaLimit := false
		for i := range cd.Analysis.Effects {
			ef := &cd.Analysis.Effects[i]
			limit := ef.SummonLimit
			if limit == nil {
				continue
			}
			hasLuaLimit = true
			if cd.EffectFor(0, 0).SummonLimit != limit {
				if ef.StringIndex == 0 {
					continue
				}
				// ActivatedEffectsThisTurn stores the low 32 bits of the string ID.
				base := uint64(code)<<32 | uint64(ef.StringIndex-1)
				if st.ActivatedEffectsThisTurn[base|uint64(code<<20)] == 0 && st.ActivatedEffectsThisTurn[base|uint64(code<<4)] == 0 {
					continue
				}
			}
			if limit.Types != 0 {
				intersectType(limit.Types)
			}
			if limit.Races != 0 {
				intersectRace(limit.Races, limit.ExtraOnly)
			}
			if limit.Attrs != 0 {
				intersectAttr(limit.Attrs, limit.ExtraOnly)
			}
		}
		if hasLuaLimit || cd.Desc == "" {
			continue
		}
		low := cd.LowerDesc()
		idx := strings.Index(low, "you cannot special summon")
		if idx < 0 {
			continue
		}
		// Extract the full sentence containing "you cannot special summon".
		start := strings.LastIndexByte(low[:idx], '.')
		if start < 0 {
			start = 0
		} else {
			start++
		}
		end := strings.IndexByte(low[idx:], '.')
		var sent string
		if end < 0 {
			sent = low[start:]
		} else {
			sent = low[start : idx+end]
		}
		// Ignore opponent-only locks or continuous while-face-up locks or inherent-SS-only text.
		if strings.Contains(sent, "your opponent cannot special summon") ||
			strings.Contains(sent, "while this card is face-up") ||
			strings.Contains(sent, "if summoned this way") {
			continue
		}
		// If the lock belongs specifically to a "banish this card" effect (e.g. Tenyi Spirit - Ashuna),
		// only enforce it if the card is actually banished (not when its non-locking hand SS was used).
		if strings.Contains(sent, "banish this card") {
			banished := false
			for _, rc := range st.Players[st.SelfPlayer&0x1].Removed {
				if rc.Code == code {
					banished = true
					break
				}
			}
			if !banished {
				continue
			}
		}
		if !strings.Contains(sent, "for the rest of this turn") &&
			!strings.Contains(sent, "until the end of the next turn") &&
			!strings.Contains(sent, "the turn you activate") &&
			!strings.Contains(sent, "during the turn you activate") {
			continue
		}
		clause := sent[idx-start:]
		extraOnly := strings.Contains(clause, "from the extra deck") && !strings.Contains(clause, "from the deck or extra deck")
		if strings.Contains(clause, "except rank 4 xyz monsters") {
			lock.rank4XyzOnly = true
			intersectType(protocol.TypeXyz)
		} else {
			var tm uint32
			if strings.Contains(clause, "except fusion monsters") || (strings.Contains(clause, "fusion monsters") && strings.Contains(clause, "except")) {
				tm |= protocol.TypeFusion
			}
			if strings.Contains(clause, "except synchro monsters") || (strings.Contains(clause, "synchro monsters") && strings.Contains(clause, "except")) {
				tm |= protocol.TypeSynchro
			}
			if strings.Contains(clause, "except xyz monsters") || (strings.Contains(clause, "xyz monsters") && strings.Contains(clause, "except")) {
				tm |= protocol.TypeXyz
			}
			if strings.Contains(clause, "except link monsters") || (strings.Contains(clause, "link monsters") && strings.Contains(clause, "except")) {
				tm |= protocol.TypeLink
			}
			if tm != 0 {
				intersectType(tm)
			}
		}
		for _, rp := range racePatterns {
			if strings.Contains(clause, rp.phrase) {
				intersectRace(rp.bit, extraOnly)
			}
		}
		for _, ap := range attrPatterns {
			if strings.Contains(clause, ap.phrase) {
				intersectAttr(ap.bit, extraOnly)
			}
		}
	}
	return lock
}

func hasExtraNormalSummonEnabler(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	// Common extra Normal Summon enablers (Time-Tearing Morganite, Double Summon,
	// Gem-Knight Seraphinite, Traptrip Garden, Floowandereeze & the Magnificent Map, etc.).
	for _, code := range []uint32{99890852, 43422537, 25862681, 12801833, 6218704, 1528054} {
		if st.ActivatedThisTurn[code] > 0 {
			return true
		}
	}
	ps := &st.Players[me&0x1]
	checkCard := func(c *state.CardInstance) bool {
		if c == nil || c.Code == 0 || !isFaceUpFieldCard(c) || lookup == nil {
			return false
		}
		if cd := lookup.Get(c.Code); cd != nil {
			low := cd.LowerDesc()
			if strings.Contains(low, "additional normal summon") ||
				strings.Contains(low, "conduct up to 2 normal summons") ||
				strings.Contains(low, "immediately after this effect resolves, normal summon") {
				return true
			}
		}
		return false
	}
	for _, m := range ps.MZone {
		if checkCard(m) {
			return true
		}
	}
	for _, s := range ps.SZone {
		if checkCard(s) {
			return true
		}
	}
	return false
}

func isSpentHOPTActivation(code uint32, desc uint64, st *state.BoardState, lookup *CardLookup) bool {
	if st == nil || lookup == nil || len(st.ActivatedEffectsThisTurn) == 0 || code == 0 {
		return false
	}
	effKey := (uint64(code) << 32) | (desc & 0xffffffff)
	if st.ActivatedEffectsThisTurn[effKey] == 0 {
		return false
	}
	if ir := lookup.Get(code).EffectFor(desc, 0); ir.Flags.Has(carddb.IRActivated) {
		return ir.IsHOPT
	}
	if lookup.IsHardOncePerTurn(code) {
		return true
	}
	if cd := lookup.Get(code); cd != nil {
		low := cd.LowerDesc()
		return strings.Contains(low, "you can only use") || strings.Contains(low, "you can only activate 1")
	}
	return false
}

// filterShadowSummonLockResponses removes actions that violate active turn-scoped summon locks,
// spent Normal Summon allowance, already-used HOPT effect activations, or once-per-turn Special Summon
// limits inside shadow simulations (where NewDuelFromState does not carry earlier-turn OCGCore turn state).
func filterShadowSummonLockResponses(p protocol.Prompt, resps [][]byte, st *state.BoardState, lookup *CardLookup) [][]byte {
	if p == nil || st == nil || lookup == nil || len(resps) <= 1 {
		return resps
	}

	// Filter spent HOPT activations on shadow SelectChainPrompt / SelectEffectYNPrompt.
	switch pr := p.(type) {
	case *protocol.SelectChainPrompt:
		if (pr.Player()&0x1) != (st.SelfPlayer&0x1) || len(st.ActivatedEffectsThisTurn) == 0 {
			return resps
		}
		filtered := make([][]byte, 0, len(resps))
		for _, r := range resps {
			if len(r) == 4 {
				idx := int(int32(binary.LittleEndian.Uint32(r)))
				if idx >= 0 && idx < len(pr.Chains) {
					ch := pr.Chains[idx]
					if isSpentHOPTActivation(ch.Code, ch.Desc, st, lookup) {
						continue
					}
				}
			}
			filtered = append(filtered, r)
		}
		if len(filtered) > 0 {
			return filtered
		}
		return resps

	case *protocol.SelectEffectYNPrompt:
		if (pr.Player()&0x1) != (st.SelfPlayer&0x1) || !isSpentHOPTActivation(pr.Code, pr.Desc, st, lookup) {
			return resps
		}
		for _, r := range resps {
			if len(r) == 4 && binary.LittleEndian.Uint32(r) == 0 {
				return [][]byte{r}
			}
		}
		return resps
	}

	idle, ok := p.(*protocol.SelectIdleCmdPrompt)
	if !ok {
		return resps
	}
	if (idle.Player() & 0x1) != (st.SelfPlayer & 0x1) {
		return resps
	}
	me := idle.Player() & 0x1
	lock := activeTurnSummonLocks(st, lookup)
	hasLocks := !lock.isEmpty()
	hasActEff := len(st.ActivatedEffectsThisTurn) > 0
	hasSS := len(st.SpecialSummonedThisTurn) > 0
	blockDuplicateNormalSummon := st.NormalSummonedThisTurn[me] && !hasExtraNormalSummonEnabler(st, me, lookup)
	liveTurn := st.LiveTurn
	if liveTurn == 0 {
		liveTurn = st.Turn
	}
	blockTurn1SetST := liveTurn == 1 && !idle.CanBP && st.ActivatedThisTurn[2511] == 0 && st.ActivatedThisTurn[29762407] == 0
	if !hasLocks && !hasActEff && !hasSS && !blockTurn1SetST && !blockDuplicateNormalSummon {
		return resps
	}
	filtered := make([][]byte, 0, len(resps))
	for _, r := range resps {
		if len(r) >= 4 {
			v := binary.LittleEndian.Uint32(r[:4])
			cmdType := v & 0xffff
			idx := int(v >> 16)
			if (cmdType == 0 || cmdType == 3) && blockDuplicateNormalSummon {
				// Prevent shadow simulations from hallucinating a second Normal Summon / Monster Set
				// after the live duel already spent this turn's Normal Summon.
				continue
			}
			if cmdType == 1 && idx >= 0 && idx < len(idle.SpSummonable) {
				code := idle.SpSummonable[idx].Code
				cd := lookup.Get(code)
				if hasLocks && !lock.allows(cd) {
					continue
				}
				// Prevent double-summoning cards restricted to "You can only Special Summon X once per turn"
				// (e.g. Sky Striker Ace - Shizuku / Kagari / Hayate) inside shadow rollouts.
				if hasSS && st.SpecialSummonedThisTurn[code] > 0 && cd != nil &&
					strings.Contains(cd.LowerDesc(), "you can only special summon") {
					continue
				}
			} else if cmdType == 5 && idx >= 0 && idx < len(idle.Activatables) {
				act := idle.Activatables[idx]
				if blockTurn1SetST && uint32(act.Location) == protocol.LocationSZone && act.Sequence < 5 {
					if cd := lookup.Get(act.Code); cd != nil {
						isTrap := (cd.Type & protocol.TypeTrap) != 0
						isSetQP := (cd.Type&protocol.TypeQuickPlay) != 0 &&
							st.Players[me].SZone[act.Sequence] != nil &&
							(st.Players[me].SZone[act.Sequence].Position&protocol.PosFaceUp) == 0
						if (isTrap || isSetQP) && !strings.Contains(cd.LowerDesc(), "turn it was set") {
							continue
						}
					}
				}
				if hasActEff && isSpentHOPTActivation(act.Code, act.Desc, st, lookup) {
					continue
				}
			}
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return resps
	}
	return filtered
}

func hasEstablishedEndBoard(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	ps := &st.Players[me&0x1]
	monCount := 0
	interactive := 0
	for _, m := range ps.MZone {
		if m == nil || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if isStrandedFieldHandTrap(cd) {
			continue
		}
		monCount++
		if cd != nil {
			if cd.Scores[carddb.IdxOmniNegate] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
				cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
				cd.Scores[carddb.IdxBossPayoff] >= 0.7 ||
				strings.Contains(cd.LowerDesc(), "during the end phase") {
				interactive++
			}
		}
	}
	if interactive > 0 || countLiveInterruptions(ps, lookup) > 0 {
		return true
	}
	// Two ordinary bodies are only an established board when the player also
	// retained a live hand trap or disruptive backrow. Otherwise the generic
	// search should keep looking for the action that turns those bodies into a
	// meaningful end board.
	return monCount >= 2 && countDisruptionBuckets(ps, lookup) > 0
}

func hasOppContinuousOrBossThreat(st *state.BoardState, opp uint8, lookup *CardLookup) bool {
	if st == nil || lookup == nil {
		return false
	}
	for _, m := range st.Players[opp&0x1].MZone {
		if m == nil || m.Code == 0 || !isFaceUpFieldCard(m) {
			continue
		}
		cd := lookup.Get(m.Code)
		if cd == nil {
			continue
		}
		if cd.RoleMask.Has(carddb.RoleFloodgate) ||
			cd.RoleMask.Has(carddb.RoleOmniNegate) ||
			cd.RoleMask.Has(carddb.RoleNegate) ||
			cd.RoleMask.Has(carddb.RoleBossPayoff) ||
			cd.Scores[carddb.IdxFloodgate] >= 0.5 ||
			cd.Scores[carddb.IdxOmniNegate] >= 0.5 ||
			cd.Scores[carddb.IdxNegate] >= 0.5 ||
			cd.Scores[carddb.IdxBossPayoff] >= 0.5 {
			return true
		}
	}
	return false
}

// sortCardSlotOnePriority returns how strongly code wants slot 0 in MSG_SORT_CHAIN
// (Chain Link 1, protected from Ash Blossom / activation negates by later chain links)
// or MSG_SORT_CARD (top card of the Deck drawn next).
func sortCardSlotOnePriority(promptType uint8, code uint32, st *state.BoardState, lookup *CardLookup) float64 {
	cd := lookup.Get(code)
	if cd == nil {
		return 0
	}
	if promptType == protocol.MsgSortChain {
		// SEGOC Chain-Blocking (チェーン隠し): put Ashable deck searches/summons and high-ceiling
		// starters/bosses at Chain Link 1, and non-Ashable / minor draw or float triggers at CL2+.
		prio := cd.Scores[carddb.IdxStarter]*4.0 +
			cd.Scores[carddb.IdxBossPayoff]*3.0 +
			cd.Scores[carddb.IdxExtender]*2.2 +
			cd.Scores[carddb.IdxOmniNegate]*2.5
		if isAshableDeckTrigger(cd) {
			prio += 6.0
		}
		low := cd.LowerDesc()
		if strings.Contains(low, "special summon") && (strings.Contains(low, "deck") || strings.Contains(low, "extra deck") || strings.Contains(low, "gy")) {
			prio += 3.0
		}
		// Non-deck simple cantrip draw triggers (e.g. Mo Ye Synchro Material draw 1) make ideal CL2 chain-blockers.
		if strings.Contains(low, "draw 1 card") && !strings.Contains(low, "from your deck") && !strings.Contains(low, "add 1") {
			prio -= 2.5
		}
		return prio
	}
	// MSG_SORT_CARD (stacking top of Deck): prioritize starters, draw power, board breakers (going 2nd), and hand traps.
	prio := cd.Scores[carddb.IdxStarter]*4.5 +
		cd.Scores[carddb.IdxDrawPower]*3.5 +
		cd.Scores[carddb.IdxExtender]*2.5 +
		cd.Scores[carddb.IdxHandTrap]*2.2 +
		cd.Scores[carddb.IdxBoardBreaker]*2.0 +
		cd.Scores[carddb.IdxOmniNegate]*2.0
	if st != nil && st.ActivatedThisTurn[code] > 0 && lookup.IsHardOncePerTurn(code) {
		prio -= 1.5
	}
	return prio
}

func scoreSortCardResponse(pr *protocol.SortCardPrompt, resp []byte, st *state.BoardState, lookup *CardLookup) float64 {
	if pr == nil || len(resp) == 0 {
		return 1.0
	}
	if len(resp) == 1 && resp[0] == 0xff {
		// Default (-1) order is identical to identity [0, 1, ..., n-1].
		n := len(pr.Cards)
		if n <= 1 {
			return 2.0
		}
		synth := make([]byte, n)
		for i := 0; i < n; i++ {
			synth[i] = byte(i)
		}
		resp = synth
	}
	n := len(pr.Cards)
	if len(resp) < n || n <= 1 {
		return 2.0
	}
	// Weight earlier ranks (rank 0 = CL1 / Top of Deck) highest so the optimal SEGOC / stack order outscores reverse.
	sc := 4.0
	denom := float64(n - 1)
	for i := 0; i < n; i++ {
		rank := int(resp[i])
		if rank < 0 || rank >= n {
			return -5.0
		}
		weight := (denom - float64(rank)) / denom // 1.0 at rank 0 down to 0.0 at rank n-1
		sc += weight * sortCardSlotOnePriority(pr.Type, pr.Cards[i].Code, st, lookup)
	}
	return sc
}

// hasRestrictedNonHandGYTriggerOnly reports whether cd's "sent to the GY" text is restricted
// strictly to Extra Deck material usage or leaving the field (so discarding it from hand does NOT trigger it).
func hasRestrictedNonHandGYTriggerOnly(cd *carddb.CardRecord) bool {
	if cd == nil {
		return false
	}
	low := cd.LowerDesc()
	if strings.Contains(low, "if this card is discarded") ||
		strings.Contains(low, "sent from the hand to the gy") ||
		strings.Contains(low, "you can banish this card from your gy") ||
		strings.Contains(low, "while this card is in your gy") ||
		strings.Contains(low, "if this card is in your gy: you can") {
		return false
	}
	return strings.Contains(low, "sent to the gy as synchro material") ||
		strings.Contains(low, "sent to the gy as fusion material") ||
		strings.Contains(low, "sent to the gy as link material") ||
		strings.Contains(low, "used as synchro material") ||
		strings.Contains(low, "used as fusion material") ||
		strings.Contains(low, "used as link material") ||
		strings.Contains(low, "sent from the field to the gy") ||
		strings.Contains(low, "from your field to the gy") ||
		strings.Contains(low, "if this card on the field is destroyed") ||
		strings.Contains(low, "destroyed by battle and sent to the gy")
}

// isLocationValidGYTrigger checks whether sending/discarding cd from loc under hint
// actually unlocks a live GY trigger or GY ignition payoff.
func isLocationValidGYTrigger(cd *carddb.CardRecord, loc uint8, hint uint64) bool {
	if !isExplicitGYOrDiscardTrigger(cd) {
		return false
	}
	if uint32(loc) == protocol.LocationHand || hint == protocol.HintMsgDiscard {
		if hasRestrictedNonHandGYTriggerOnly(cd) {
			return false
		}
	}
	return true
}

func handContainsCardCode(hand []state.CardInstance, code uint32) bool {
	for _, c := range hand {
		if c.Code == code {
			return true
		}
	}
	return false
}

func cardDiscardsOrSendsFromHandForCost(cd *carddb.CardRecord, lookup *CardLookup) bool {
	if cd == nil {
		return false
	}
	low := cd.LowerDesc()
	if strings.Contains(low, "discard 1 ") || strings.Contains(low, "discard 1other") ||
		strings.Contains(low, "discard 1 other") || strings.Contains(low, "send 1 other card from your hand") ||
		strings.Contains(low, "send 1 card from your hand to the gy;") ||
		strings.Contains(low, "discard 1 card;") {
		return true
	}
	if lookup != nil && lookup.HasEffectCost(cd.ID) {
		if semi := strings.IndexByte(low, ';'); semi > 0 {
			costClause := low[:semi]
			if strings.Contains(costClause, "discard") && !strings.Contains(costClause, "discard this card") {
				return true
			}
			if strings.Contains(costClause, "from your hand") && strings.Contains(costClause, "to the gy") &&
				!strings.Contains(costClause, "send this card from your hand") {
				return true
			}
		}
	}
	return false
}

func hasUnactivatedStarterInSummonable(summonable []protocol.IdleCard, st *state.BoardState, lookup *CardLookup) bool {
	for _, s := range summonable {
		if st != nil && st.ActivatedThisTurn[s.Code] > 0 {
			continue
		}
		cd := lookup.Get(s.Code)
		if cd == nil {
			continue
		}
		isPureHT := (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.Scores[carddb.IdxHandTrap] >= 0.5) && !cd.RoleMask.Has(carddb.RoleStarter)
		if isPureHT {
			continue
		}
		if (cd.Level&0xff) <= 4 && (cd.Scores[carddb.IdxStarter] >= 0.55 || cd.RoleMask.Has(carddb.RoleStarter)) {
			return true
		}
	}
	return false
}

func hasExtraHandDiscardFodder(hand []state.CardInstance, activatorCode uint32, st *state.BoardState, lookup *CardLookup) bool {
	skippedActivator := false
	for _, h := range hand {
		if h.Code == 0 {
			continue
		}
		if h.Code == activatorCode && !skippedActivator {
			skippedActivator = true
			continue
		}
		cd := lookup.Get(h.Code)
		if cd == nil {
			continue
		}
		if isLocationValidGYTrigger(cd, uint8(protocol.LocationHand), protocol.HintMsgDiscard) &&
			cd.Scores[carddb.IdxStarter] < 0.55 {
			return true
		}
		if st != nil && st.ActivatedThisTurn[h.Code] > 0 && lookup.IsHardOncePerTurn(h.Code) {
			return true
		}
	}
	return false
}

func hasUnsetDisruptiveBackrow(ssetable []protocol.IdleCard, st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if len(ssetable) == 0 || st == nil {
		return false
	}
	if countSZone(st.Players[me&0x1]) >= 4 {
		return false
	}
	for _, s := range ssetable {
		cd := lookup.Get(s.Code)
		if cd == nil {
			continue
		}
		isTrap := (cd.Type & protocol.TypeTrap) != 0
		isQP := (cd.Type & protocol.TypeQuickPlay) != 0
		if !isTrap && !isQP {
			continue
		}
		dup := false
		for _, existing := range st.Players[me&0x1].SZone {
			if existing != nil && existing.Code == s.Code && (existing.Position&protocol.PosFaceUp) == 0 {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if isTrap || cd.Scores[carddb.IdxQuickDisruption] >= 0.5 || cd.Scores[carddb.IdxNegate] >= 0.5 ||
			cd.RoleMask.Has(carddb.RoleQuickDisruption|carddb.RoleNegate|carddb.RoleOmniNegate) {
			return true
		}
	}
	return false
}

func hasLiveCooclockSetup(st *state.BoardState, me uint8, ssetable []protocol.IdleCard, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	ps := &st.Players[me&0x1]
	hasLabrynth := false
	for _, m := range ps.MZone {
		if m != nil && isFaceUpFieldCard(m) {
			if cd := lookup.Get(m.Code); cd != nil && strings.Contains(cd.LowerName(), "labrynth") {
				hasLabrynth = true
				break
			}
		}
	}
	if !hasLabrynth {
		for _, h := range ps.Hand {
			if h.Code != 2511 {
				if cd := lookup.Get(h.Code); cd != nil && (cd.Type&protocol.TypeMonster) != 0 && strings.Contains(cd.LowerName(), "labrynth") {
					hasLabrynth = true
					break
				}
			}
		}
	}
	if !hasLabrynth {
		return false
	}
	if len(ssetable) > 0 {
		for _, s := range ssetable {
			if cd := lookup.Get(s.Code); cd != nil && (cd.Type&protocol.TypeTrap) != 0 {
				return true
			}
		}
	}
	for _, s := range ps.SZone {
		if s != nil && (s.Position&protocol.PosFaceUp) == 0 {
			if cd := lookup.Get(s.Code); cd == nil || (cd.Type&protocol.TypeTrap) != 0 {
				return true
			}
		}
	}
	for _, h := range ps.Hand {
		if cd := lookup.Get(h.Code); cd != nil && (cd.Type&protocol.TypeTrap) != 0 {
			return true
		}
	}
	return false
}

func hasOppTurnCooclockCombo(st *state.BoardState, me uint8, lookup *CardLookup) bool {
	if st == nil {
		return false
	}
	ps := &st.Players[me&0x1]
	controlsLabrynth := false
	for _, m := range ps.MZone {
		if m != nil && isFaceUpFieldCard(m) {
			if cd := lookup.Get(m.Code); cd != nil && strings.Contains(cd.LowerName(), "labrynth") {
				controlsLabrynth = true
				break
			}
		}
	}
	if !controlsLabrynth {
		return false
	}
	for _, cl := range st.CurrentChain {
		if (cl.Controller & 0x1) == (me & 0x1) {
			if cd := lookup.Get(cl.Code); cd != nil && strings.Contains(cd.LowerDesc(), "set 1") && strings.Contains(cd.LowerDesc(), "trap") {
				return true
			}
		}
	}
	for _, h := range ps.Hand {
		if h.Code == 73602965 { // Arias the Labrynth Butler
			return true
		}
	}
	return false
}

func oppHasMonsterInGrave(grave []state.CardInstance, lookup *CardLookup) bool {
	for _, g := range grave {
		if g.Code == 0 {
			continue
		}
		if (g.Type & protocol.TypeMonster) != 0 {
			return true
		}
		if cd := lookup.Get(g.Code); cd != nil && (cd.Type&protocol.TypeMonster) != 0 {
			return true
		}
	}
	return false
}

func oppHasCodeInGrave(grave []state.CardInstance, code uint32) bool {
	if code == 0 {
		return false
	}
	for _, g := range grave {
		if g.Code == code {
			return true
		}
	}
	return false
}

func oppChainHasActiveCode(chain []state.ChainLink, opp uint8, code uint32) bool {
	if code == 0 {
		return false
	}
	for i := len(chain) - 1; i >= 0; i-- {
		cl := chain[i]
		if (cl.Controller&0x1) == (opp&0x1) && !cl.Negated && cl.Code == code {
			return true
		}
	}
	return false
}

// searchHandPlayabilityDelta adjusts HintMsgAToHand / HintMsgRToHand scores so tutor effects
// prioritize immediately Normal-Summonable Level <= 4 starters when our Normal Summon is still
// open (e.g. searching Swordsoul of Mo Ye over The Iris Swordsoul), and penalize Level 5+ bricks
// whose Special Summon condition is offline or absent.
func searchHandPlayabilityDelta(cd *carddb.CardRecord, me uint8, st *state.BoardState, lookup *CardLookup) float64 {
	if cd == nil || (cd.Type&protocol.TypeMonster) == 0 || isStrandedFieldHandTrap(cd) {
		return 0
	}
	lv := cd.Level & 0xff
	if lv >= 1 && lv <= 4 {
		isStarter := cd.Scores[carddb.IdxStarter] >= 0.5 || cd.RoleMask.Has(carddb.RoleStarter)
		if isStarter && (st == nil || !st.NormalSummonedThisTurn[me&0x1]) {
			hasOtherLowStarter := false
			if st != nil {
				for _, h := range st.Players[me&0x1].Hand {
					if h.Code == 0 || st.ActivatedThisTurn[h.Code] > 0 {
						continue
					}
					if hcd := lookup.Get(h.Code); hcd != nil && !isStrandedFieldHandTrap(hcd) &&
						(hcd.Type&protocol.TypeMonster) != 0 && (hcd.Level&0xff) <= 4 &&
						(hcd.Scores[carddb.IdxStarter] >= 0.5 || hcd.RoleMask.Has(carddb.RoleStarter)) {
						hasOtherLowStarter = true
						break
					}
				}
			}
			if !hasOtherLowStarter {
				return 6.5
			}
		}
		return 0
	}
	if lv >= 5 && (cd.Type&protocol.TypeRitual) == 0 {
		low := cd.LowerDesc()
		hasHandAction := strings.Contains(low, "special summon this card (from your hand)") ||
			strings.Contains(low, "special summon this card from your hand") ||
			strings.Contains(low, "in your hand: you can") ||
			strings.Contains(low, "from your hand; special summon") ||
			strings.Contains(low, "discard this card") ||
			strings.Contains(low, "reveal this card in your hand")
		if !hasHandAction {
			return -6.0
		}
		if strings.Contains(low, "whose effects are negated") {
			return -6.5
		}
		if st != nil && countMZone(st.Players[1-(me&0x1)]) == 0 &&
			(strings.Contains(low, "only your opponent controls a monster") ||
				strings.Contains(low, "if your opponent controls a monster, and you control no")) {
			return -5.5
		}
	}
	return 0
}
