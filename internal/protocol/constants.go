package protocol

// Card locations (from ocgapi_constants.h).
const (
	LocationDeck    uint32 = 0x01
	LocationHand    uint32 = 0x02
	LocationMZone   uint32 = 0x04
	LocationSZone   uint32 = 0x08
	LocationGrave   uint32 = 0x10
	LocationRemoved uint32 = 0x20
	LocationExtra   uint32 = 0x40
	LocationOverlay uint32 = 0x80
	LocationOnField uint32 = LocationMZone | LocationSZone
)

// Card positions.
const (
	PosFaceUpAttack    uint32 = 0x1
	PosFaceDownAttack  uint32 = 0x2
	PosFaceUpDefense   uint32 = 0x4
	PosFaceDownDefense uint32 = 0x8
	PosFaceUp          uint32 = PosFaceUpAttack | PosFaceUpDefense
	PosFaceDown        uint32 = PosFaceDownAttack | PosFaceDownDefense
	PosAttack          uint32 = PosFaceUpAttack | PosFaceDownAttack
	PosDefense         uint32 = PosFaceUpDefense | PosFaceDownDefense
)

// Card types.
const (
	TypeMonster     uint32 = 0x1
	TypeSpell       uint32 = 0x2
	TypeTrap        uint32 = 0x4
	TypeNormal      uint32 = 0x10
	TypeEffect      uint32 = 0x20
	TypeFusion      uint32 = 0x40
	TypeRitual      uint32 = 0x80
	TypeTrapMonster uint32 = 0x100
	TypeSpirit      uint32 = 0x200
	TypeUnion       uint32 = 0x400
	TypeGemini      uint32 = 0x800
	TypeTuner       uint32 = 0x1000
	TypeSynchro     uint32 = 0x2000
	TypeToken       uint32 = 0x4000
	TypeMaximum     uint32 = 0x8000
	TypeQuickPlay   uint32 = 0x10000
	TypeContinuous  uint32 = 0x20000
	TypeEquip       uint32 = 0x40000
	TypeField       uint32 = 0x80000
	TypeCounter     uint32 = 0x100000
	TypeFlip        uint32 = 0x200000
	TypeToon        uint32 = 0x400000
	TypeXyz         uint32 = 0x800000
	TypePendulum    uint32 = 0x1000000
	TypeSpSummon    uint32 = 0x2000000
	TypeLink        uint32 = 0x4000000
)

// Attributes.
const (
	AttributeEarth  uint32 = 0x01
	AttributeWater  uint32 = 0x02
	AttributeFire   uint32 = 0x04
	AttributeWind   uint32 = 0x08
	AttributeLight  uint32 = 0x10
	AttributeDark   uint32 = 0x20
	AttributeDivine uint32 = 0x40
)

// Duel phases.
const (
	PhaseDraw        uint16 = 0x01
	PhaseStandby     uint16 = 0x02
	PhaseMain1       uint16 = 0x04
	PhaseBattleStart uint16 = 0x08
	PhaseBattleStep  uint16 = 0x10
	PhaseDamage      uint16 = 0x20
	PhaseDamageCal   uint16 = 0x40
	PhaseBattle      uint16 = 0x80
	PhaseMain2       uint16 = 0x100
	PhaseEnd         uint16 = 0x200
)

// Duel mode flags.
const (
	DuelTestMode                 uint64 = 0x01
	DuelAttackFirstTurn          uint64 = 0x02
	DuelUseTrapsInNewChain       uint64 = 0x04
	Duel6StepBattleStep          uint64 = 0x08
	DuelPseudoShuffle            uint64 = 0x10
	DuelTriggerWhenPrivate       uint64 = 0x20
	DuelSimpleAI                 uint64 = 0x40
	DuelRelay                    uint64 = 0x80
	DuelPZone                    uint64 = 0x800
	DuelEMZone                   uint64 = 0x2000
	DuelFSXMMZone                uint64 = 0x4000
	DuelTrapMonstersNotUseZone   uint64 = 0x8000
	DuelTriggerOnlyInLocation    uint64 = 0x20000
	DuelModeMR5                  uint64 = DuelPZone | DuelEMZone | DuelFSXMMZone | DuelTrapMonstersNotUseZone | DuelTriggerOnlyInLocation
)

// Query flags.
const (
	QueryCode        uint32 = 0x1
	QueryPosition    uint32 = 0x2
	QueryAlias       uint32 = 0x4
	QueryType        uint32 = 0x8
	QueryLevel       uint32 = 0x10
	QueryRank        uint32 = 0x20
	QueryAttribute   uint32 = 0x40
	QueryRace        uint32 = 0x80
	QueryAttack      uint32 = 0x100
	QueryDefense     uint32 = 0x200
	QueryBaseAttack  uint32 = 0x400
	QueryBaseDefense uint32 = 0x800
	QueryReason      uint32 = 0x1000
	QueryReasonCard  uint32 = 0x2000
	QueryEquipCard   uint32 = 0x4000
	QueryTargetCard  uint32 = 0x8000
	QueryOverlayCard uint32 = 0x10000
	QueryCounters    uint32 = 0x20000
	QueryOwner       uint32 = 0x40000
	QueryStatus      uint32 = 0x80000
	QueryIsPublic    uint32 = 0x100000
	QueryLScale      uint32 = 0x200000
	QueryRScale      uint32 = 0x400000
	QueryLink        uint32 = 0x800000
	QueryIsHidden    uint32 = 0x1000000
	QueryCover       uint32 = 0x2000000
	QueryEnd         uint32 = 0x80000000
)

// OCGAPI MSG_* opcodes.
const (
	MsgRetry               uint8 = 1
	MsgHint                uint8 = 2
	MsgWaiting             uint8 = 3
	MsgStart               uint8 = 4
	MsgWin                 uint8 = 5
	MsgUpdateData          uint8 = 6
	MsgUpdateCard          uint8 = 7
	MsgRequestDeck         uint8 = 8
	MsgSelectBattleCmd     uint8 = 10
	MsgSelectIdleCmd       uint8 = 11
	MsgSelectEffectYN      uint8 = 12
	MsgSelectYesNo         uint8 = 13
	MsgSelectOption        uint8 = 14
	MsgSelectCard          uint8 = 15
	MsgSelectChain         uint8 = 16
	MsgSelectPlace         uint8 = 18
	MsgSelectPosition      uint8 = 19
	MsgSelectTribute       uint8 = 20
	MsgSortChain           uint8 = 21
	MsgSelectCounter       uint8 = 22
	MsgSelectSum           uint8 = 23
	MsgSelectDisfield      uint8 = 24
	MsgSortCard            uint8 = 25
	MsgSelectUnselectCard  uint8 = 26
	MsgConfirmDeckTop      uint8 = 30
	MsgConfirmCards        uint8 = 31
	MsgShuffleDeck         uint8 = 32
	MsgShuffleHand         uint8 = 33
	MsgRefreshDeck         uint8 = 34
	MsgSwapGraveDeck       uint8 = 35
	MsgShuffleSetCard      uint8 = 36
	MsgReverseDeck         uint8 = 37
	MsgDeckTop             uint8 = 38
	MsgShuffleExtra        uint8 = 39
	MsgNewTurn             uint8 = 40
	MsgNewPhase            uint8 = 41
	MsgConfirmExtraTop     uint8 = 42
	MsgMove                uint8 = 50
	MsgPosChange           uint8 = 53
	MsgSet                 uint8 = 54
	MsgSwap                uint8 = 55
	MsgFieldDisabled       uint8 = 56
	MsgSummoning           uint8 = 60
	MsgSummoned            uint8 = 61
	MsgSpSummoning         uint8 = 62
	MsgSpSummoned          uint8 = 63
	MsgFlipSummoning       uint8 = 64
	MsgFlipSummoned        uint8 = 65
	MsgChaining            uint8 = 70
	MsgChained             uint8 = 71
	MsgChainSolving        uint8 = 72
	MsgChainSolved         uint8 = 73
	MsgChainEnd            uint8 = 74
	MsgChainNegated        uint8 = 75
	MsgChainDisabled       uint8 = 76
	MsgCardSelected        uint8 = 80
	MsgRandomSelected      uint8 = 81
	MsgBecomeTarget        uint8 = 83
	MsgDraw                uint8 = 90
	MsgDamage              uint8 = 91
	MsgRecover             uint8 = 92
	MsgEquip               uint8 = 93
	MsgLPUpdate            uint8 = 94
	MsgUnequip             uint8 = 95
	MsgCardTarget          uint8 = 96
	MsgCancelTarget        uint8 = 97
	MsgPayLPCost           uint8 = 100
	MsgAddCounter          uint8 = 101
	MsgRemoveCounter       uint8 = 102
	MsgAttack              uint8 = 110
	MsgBattle              uint8 = 111
	MsgAttackDisabled      uint8 = 112
	MsgDamageStepStart     uint8 = 113
	MsgDamageStepEnd       uint8 = 114
	MsgMissedEffect        uint8 = 120
	MsgBeChainTarget       uint8 = 121
	MsgCreateRelation      uint8 = 122
	MsgReleaseRelation     uint8 = 123
	MsgTossCoin            uint8 = 130
	MsgTossDice            uint8 = 131
	MsgRockPaperScissors uint8 = 132
	MsgHandRes             uint8 = 133
	MsgAnnounceRace        uint8 = 140
	MsgAnnounceAttrib      uint8 = 141
	MsgAnnounceCard        uint8 = 142
	MsgAnnounceNumber      uint8 = 143
	MsgCardHint            uint8 = 160
	MsgTagSwap             uint8 = 161
	MsgReloadField         uint8 = 162
	MsgAIName              uint8 = 163
	MsgShowHint            uint8 = 164
	MsgPlayerHint          uint8 = 165
	MsgMatchKill           uint8 = 170
	MsgCustomMsg           uint8 = 180
	MsgRemoveCards         uint8 = 190
)

// MSG_HINT types (from constant.lua).
const (
	HintEvent       uint8 = 1
	HintMessage     uint8 = 2
	HintSelectMsg   uint8 = 3
	HintOpSelected  uint8 = 4
	HintEffect      uint8 = 5
	HintRace        uint8 = 6
	HintAttrib      uint8 = 7
	HintCode        uint8 = 8
	HintNumber      uint8 = 9
	HintCard        uint8 = 10
	HintZone        uint8 = 11
	HintSkill       uint8 = 200
	HintSkillCover  uint8 = 201
	HintSkillFlip   uint8 = 202
	HintSkillRemove uint8 = 203
)

// Standard HINTMSG_* codes sent in MSG_HINT(HINT_SELECTMSG) (from constant.lua).
const (
	HintMsgRelease         uint64 = 500
	HintMsgDiscard         uint64 = 501
	HintMsgDestroy         uint64 = 502
	HintMsgRemove          uint64 = 503
	HintMsgToGrave         uint64 = 504
	HintMsgRToHand         uint64 = 505
	HintMsgAToHand         uint64 = 506
	HintMsgToDeck          uint64 = 507
	HintMsgSummon          uint64 = 508
	HintMsgSpSummon        uint64 = 509
	HintMsgSet             uint64 = 510
	HintMsgFMaterial       uint64 = 511
	HintMsgSMaterial       uint64 = 512
	HintMsgXMaterial       uint64 = 513
	HintMsgFaceUp          uint64 = 514
	HintMsgFaceDown        uint64 = 515
	HintMsgAttack          uint64 = 516
	HintMsgDefense         uint64 = 517
	HintMsgEquip           uint64 = 518
	HintMsgRemoveXyz       uint64 = 519
	HintMsgControl         uint64 = 520
	HintMsgDesReplace      uint64 = 521
	HintMsgFaceUpAttack    uint64 = 522
	HintMsgFaceUpDefense   uint64 = 523
	HintMsgFaceDownAttack  uint64 = 524
	HintMsgFaceDownDefense uint64 = 525
	HintMsgConfirm         uint64 = 526
	HintMsgToField         uint64 = 527
	HintMsgPosChange       uint64 = 528
	HintMsgSelf            uint64 = 529
	HintMsgOppo            uint64 = 530
	HintMsgTribute         uint64 = 531
	HintMsgDeattachFrom    uint64 = 532
	HintMsgLMaterial       uint64 = 533
	HintMsgAttackTarget    uint64 = 549
	HintMsgEffect          uint64 = 550
	HintMsgTarget          uint64 = 551
	HintMsgSelect          uint64 = 560
	HintMsgNegate          uint64 = 575
	HintMsgAttach          uint64 = 578
	HintMsgRToGrave        uint64 = 579
)

// Announce Card RPN opcodes.
const (
	OpcodeAdd          uint64 = 0x4000000000000000
	OpcodeSub          uint64 = 0x4000000100000000
	OpcodeMul          uint64 = 0x4000000200000000
	OpcodeDiv          uint64 = 0x4000000300000000
	OpcodeAnd          uint64 = 0x4000000400000000
	OpcodeOr           uint64 = 0x4000000500000000
	OpcodeNeg          uint64 = 0x4000000600000000
	OpcodeNot          uint64 = 0x4000000700000000
	OpcodeBAnd         uint64 = 0x4000000800000000
	OpcodeBOr          uint64 = 0x4000000900000000
	OpcodeBNot         uint64 = 0x4000001000000000
	OpcodeBXor         uint64 = 0x4000001100000000
	OpcodeLShift       uint64 = 0x4000001200000000
	OpcodeRShift       uint64 = 0x4000001300000000
	OpcodeAllowAliases uint64 = 0x4000001400000000
	OpcodeAllowTokens  uint64 = 0x4000001500000000
	OpcodeIsCode       uint64 = 0x4000010000000000
	OpcodeIsSetCard    uint64 = 0x4000010100000000
	OpcodeIsType       uint64 = 0x4000010200000000
	OpcodeIsRace       uint64 = 0x4000010300000000
	OpcodeIsAttribute  uint64 = 0x4000010400000000
	OpcodeGetCode      uint64 = 0x4000010500000000
	OpcodeGetSetCard   uint64 = 0x4000010600000000
	OpcodeGetType      uint64 = 0x4000010700000000
	OpcodeGetRace      uint64 = 0x4000010800000000
	OpcodeGetAttribute uint64 = 0x4000010900000000
)

// Special card codes referenced in ocgcore announce checks.
const (
	CardMarineDolphin uint32 = 78734254
	CardTwinkleMoss   uint32 = 13857930
)

// EDOPro TCP CTOS/STOC protocol opcodes and version constants (from network.h / config.h).
const (
	ClientVersionMajor uint8  = 41
	ClientVersionMinor uint8  = 0
	CoreVersionMajor   uint8  = 11
	CoreVersionMinor   uint8  = 0
	ServerHandshake    uint32 = 4043399681

	CTOSResponse        uint8 = 0x01
	CTOSUpdateDeck      uint8 = 0x02
	CTOSHandResult      uint8 = 0x03
	CTOSTPResult        uint8 = 0x04
	CTOSPlayerInfo      uint8 = 0x10
	CTOSCreateGame      uint8 = 0x11
	CTOSJoinGame        uint8 = 0x12
	CTOSLeaveGame       uint8 = 0x13
	CTOSSurrender       uint8 = 0x14
	CTOSTimeConfirm     uint8 = 0x15
	CTOSChat            uint8 = 0x16
	CTOSHSToDuelist     uint8 = 0x20
	CTOSHSToObserver    uint8 = 0x21
	CTOSHSReady         uint8 = 0x22
	CTOSHSNotReady      uint8 = 0x23
	CTOSHSKick          uint8 = 0x24
	CTOSHSStart         uint8 = 0x25
	CTOSRematchResponse uint8 = 0xf0

	STOCGameMsg         uint8 = 0x01
	STOCErrorMsg        uint8 = 0x02
	STOCSelectHand      uint8 = 0x03
	STOCSelectTP        uint8 = 0x04
	STOCHandResult      uint8 = 0x05
	STOCTPResult        uint8 = 0x06
	STOCChangeSide      uint8 = 0x07
	STOCWaitingSide     uint8 = 0x08
	STOCCreateGame      uint8 = 0x11
	STOCJoinGame        uint8 = 0x12
	STOCTypeChange      uint8 = 0x13
	STOCLeaveGame       uint8 = 0x14
	STOCDuelStart       uint8 = 0x15
	STOCDuelEnd         uint8 = 0x16
	STOCReplay          uint8 = 0x17
	STOCTimeLimit       uint8 = 0x18
	STOCChat            uint8 = 0x19
	STOCPlayerEnter     uint8 = 0x20
	STOCPlayerChange    uint8 = 0x21
	STOCWatchChange     uint8 = 0x22
	STOCNewReplay       uint8 = 0x30
	STOCCatchup         uint8 = 0xf0
	STOCRematch         uint8 = 0xf1
	STOCWaitingRematch  uint8 = 0xf2
	STOCChat2           uint8 = 0xf3
)
