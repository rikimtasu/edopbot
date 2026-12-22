package protocol

import "encoding/binary"

// ViewerMessage applies the server's privacy rules before either client sees
// a core frame. Keep the original intact for the observer and full replay.
func ViewerMessage(f RawMsg, viewer byte) (RawMsg, bool) {
	b := f.Body
	le := binary.LittleEndian
	hide := func(at int) {
		if at+4 <= len(b) {
			if &f.Body[0] == &b[0] {
				f.Body = append([]byte(nil), b...)
			}
			clear(f.Body[at : at+4])
		}
	}
	switch f.Type {
	case MsgHint:
		if len(b) < 2 {
			return f, false
		}
		switch b[0] {
		case HintSkill, HintEvent, HintMessage, HintSelectMsg, HintEffect:
			return f, b[1] == viewer
		case HintOpSelected, HintRace, HintAttrib, HintCode, HintNumber, HintZone:
			return f, b[1] != viewer
		}
	case MsgConfirmCards:
		if len(b) >= 11 && (uint32(b[10]) == LocationDeck || uint32(b[10]) == LocationExtra) {
			return f, b[0] == viewer
		}
	case MsgDraw:
		if len(b) >= 5 && b[0] != viewer {
			for off := 5; off+8 <= len(b); off += 8 {
				if le.Uint32(b[off+4:])&PosFaceUp == 0 {
					hide(off)
				}
			}
		}
	case MsgShuffleHand, MsgShuffleExtra:
		if len(b) >= 5 && b[0] != viewer {
			for off := 5; off+4 <= len(b); off += 4 {
				hide(off)
			}
		}
	case MsgSet:
		hide(0)
	case MsgMove, MsgSpSummoning, MsgSwap:
		maskAt := func(codeOffset, locOffset int) {
			if locOffset+10 > len(b) {
				return
			}
			c, l, pos := b[locOffset], b[locOffset+1], le.Uint32(b[locOffset+6:])
			if c != viewer && isHiddenLocation(l, pos) {
				hide(codeOffset)
			}
		}
		if f.Type == MsgMove {
			maskAt(0, 14)
		} else {
			maskAt(0, 4)
		}
		if f.Type == MsgSwap {
			maskAt(14, 18)
		}
	}
	return f, true
}

// MaskSelection redacts opponent card codes in a parsed prompt in place.
// Both clients resolve the opponent's public targets by location. Core
// selection packets can also contain the identities of face-down cards.
func MaskSelection(p Prompt) {
	mask := func(cards []SelectCardItem) {
		for i, c := range cards {
			if c.Loc.Controller != p.Player() {
				cards[i].Code = 0
			}
		}
	}
	switch q := p.(type) {
	case *SelectCardPrompt:
		mask(q.Cards)
	case *SelectUnselectCardPrompt:
		mask(q.SelectCards)
		mask(q.UnselectCards)
	case *SelectTributePrompt:
		for i, c := range q.Cards {
			if c.Controller != p.Player() {
				q.Cards[i].Code = 0
			}
		}
	}
}

func isHiddenLocation(loc uint8, pos uint32) bool {
	if (loc & uint8(LocationOverlay)) != 0 {
		return false
	}
	switch uint32(loc) {
	case LocationDeck, LocationHand:
		return true
	case LocationExtra:
		return (pos & PosFaceUp) == 0
	case LocationMZone, LocationSZone, LocationRemoved:
		return (pos & PosFaceDown) != 0
	default:
		return false
	}
}
