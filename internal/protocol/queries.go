package protocol

import (
	"encoding/binary"
	"fmt"
)

// QueriedCard holds the decoded TLV fields for a card slot from OCG_DuelQueryLocation.
type QueriedCard struct {
	Empty       bool
	Flags       uint32
	Code        uint32
	Position    uint32
	Alias       uint32
	Type        uint32
	Level       uint32
	Rank        uint32
	Attribute   uint32
	Race        uint64
	Attack      int32
	Defense     int32
	BaseAttack  int32
	BaseDefense int32
	Reason      uint32
	ReasonCard  LocInfo
	EquipCard   LocInfo
	TargetCards []LocInfo
	Overlays    []uint32
	Counters    []uint32
	Owner       uint8
	Status      uint32
	IsPublic    uint8
	LScale      uint32
	RScale      uint32
	Link        uint32
	LinkMarker  uint32
	IsHidden    uint8
	Cover       uint32
}

// ParseLocationQuery decodes the OCG v11.0 TLV payload returned by OCG_DuelQueryLocation.
func ParseLocationQuery(buf []byte) ([]QueriedCard, error) {
	if len(buf) < 4 {
		return nil, fmt.Errorf("protocol: short query buffer (%d bytes)", len(buf))
	}
	bodyLen := int(binary.LittleEndian.Uint32(buf[:4]))
	if 4+bodyLen > len(buf) {
		return nil, fmt.Errorf("protocol: query body len %d exceeds buffer %d", bodyLen, len(buf))
	}
	r := byteReader{b: buf[4 : 4+bodyLen]}
	var cards []QueriedCard

	for r.rem() > 0 {
		qc, err := parseOneQuery(&r)
		if err != nil {
			return nil, err
		}
		cards = append(cards, qc)
	}
	return cards, nil
}

func parseOneQuery(r *byteReader) (QueriedCard, error) {
	var qc QueriedCard
	for {
		chunkSize, err := r.u16()
		if err != nil {
			return qc, err
		}
		if chunkSize == 0 {
			qc.Empty = true
			return qc, nil
		}
		if chunkSize < 4 || r.rem() < int(chunkSize) {
			return qc, fmt.Errorf("protocol: invalid query chunk size %d (rem %d)", chunkSize, r.rem())
		}
		chunkStart := r.off
		flag, err := r.u32()
		if err != nil {
			return qc, err
		}
		if flag == QueryEnd {
			return qc, nil
		}
		qc.Flags |= flag
		switch flag {
		case QueryCode:
			qc.Code, err = r.u32()
		case QueryPosition:
			qc.Position, err = r.u32()
		case QueryAlias:
			qc.Alias, err = r.u32()
		case QueryType:
			qc.Type, err = r.u32()
		case QueryLevel:
			qc.Level, err = r.u32()
		case QueryRank:
			qc.Rank, err = r.u32()
		case QueryAttribute:
			qc.Attribute, err = r.u32()
		case QueryRace:
			qc.Race, err = r.u64()
		case QueryAttack:
			var v uint32
			v, err = r.u32()
			qc.Attack = int32(v)
		case QueryDefense:
			var v uint32
			v, err = r.u32()
			qc.Defense = int32(v)
		case QueryBaseAttack:
			var v uint32
			v, err = r.u32()
			qc.BaseAttack = int32(v)
		case QueryBaseDefense:
			var v uint32
			v, err = r.u32()
			qc.BaseDefense = int32(v)
		case QueryReason:
			qc.Reason, err = r.u32()
		case QueryOwner:
			qc.Owner, err = r.u8()
		case QueryStatus:
			qc.Status, err = r.u32()
		case QueryIsPublic:
			qc.IsPublic, err = r.u8()
		case QueryLScale:
			qc.LScale, err = r.u32()
		case QueryRScale:
			qc.RScale, err = r.u32()
		case QueryIsHidden:
			qc.IsHidden, err = r.u8()
		case QueryCover:
			qc.Cover, err = r.u32()
		case QueryReasonCard:
			qc.ReasonCard, err = r.locInfo()
		case QueryEquipCard:
			qc.EquipCard, err = r.locInfo()
		case QueryTargetCard:
			var cnt uint32
			cnt, err = r.u32()
			if err == nil {
				qc.TargetCards = make([]LocInfo, cnt)
				for i := range qc.TargetCards {
					qc.TargetCards[i], err = r.locInfo()
					if err != nil {
						break
					}
				}
			}
		case QueryOverlayCard:
			var cnt uint32
			cnt, err = r.u32()
			if err == nil {
				qc.Overlays = make([]uint32, cnt)
				for i := range qc.Overlays {
					qc.Overlays[i], err = r.u32()
					if err != nil {
						break
					}
				}
			}
		case QueryCounters:
			var cnt uint32
			cnt, err = r.u32()
			if err == nil {
				qc.Counters = make([]uint32, cnt)
				for i := range qc.Counters {
					qc.Counters[i], err = r.u32()
					if err != nil {
						break
					}
				}
			}
		case QueryLink:
			qc.Link, err = r.u32()
			if err == nil {
				qc.LinkMarker, err = r.u32()
			}
		default:
			r.off = chunkStart + int(chunkSize)
		}
		if err != nil {
			return qc, err
		}
		// Ensure alignment with declared chunkSize
		if r.off != chunkStart+int(chunkSize) {
			r.off = chunkStart + int(chunkSize)
		}
	}
}
