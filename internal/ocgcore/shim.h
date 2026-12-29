#pragma once
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct ShimEnv ShimEnv;
typedef struct ShimDuel ShimDuel;

typedef enum ShimStatus {
    SHIM_STATUS_ERROR    = -2,
    SHIM_STATUS_RETRY    = -1,
    SHIM_STATUS_END      = 0, /* matches OCG_DUEL_STATUS_END */
    SHIM_STATUS_AWAITING = 1, /* matches OCG_DUEL_STATUS_AWAITING */
    SHIM_STATUS_CONTINUE = 2  /* matches OCG_DUEL_STATUS_CONTINUE */
} ShimStatus;

typedef struct ShimDuelConfig {
    uint64_t seed[4];
    uint64_t flags;               /* 0 defaults to DUEL_MODE_MR5 (0x2e800ULL) */
    uint32_t lp[2];               /* 0 defaults to 8000 */
    uint32_t start_hand[2];       /* 0 defaults to 5 */
    uint32_t draw_count[2];       /* 0 defaults to 1 */
    const uint32_t* main_deck[2]; /* index 0 = top of deck */
    uint32_t main_count[2];
    const uint32_t* extra_deck[2];
    uint32_t extra_count[2];
} ShimDuelConfig;

typedef struct ShimPlacedCard {
    uint32_t code;
    uint8_t  owner;
    uint8_t  con;
    uint32_t loc;
    uint32_t seq;
    uint32_t pos;
} ShimPlacedCard;

typedef struct ShimStateConfig {
    uint64_t              seed[4];
    uint64_t              flags;       /* 0 defaults to DUEL_MODE_MR5 */
    uint32_t              lp[2];       /* 0 defaults to 8000 */
    uint8_t               turn_player; /* metadata; caller swaps seats 0<->1 when TurnPlayer==1 */
    const ShimPlacedCard* cards;
    uint32_t              card_count;
} ShimStateConfig;

typedef struct ShimStepResult {
    int32_t        status;          /* ShimStatus */
    const uint8_t* msg_data;        /* duel-owned concatenated [u32 len][u8 type][payload]... */
    uint32_t       msg_len;
    uint8_t        last_msg_type;   /* final MSG_* opcode in batch */
    uint8_t        awaiting_player; /* 0 or 1 when status == SHIM_STATUS_AWAITING */
    uint8_t        winner;          /* 0, 1, or 2 (draw) when MSG_WIN observed, else 0xFF */
    uint8_t        win_reason;
} ShimStepResult;

ShimEnv*  shim_env_create(const char* cards_cdb_path, const char* scripts_dir, const char* fallback_dir);
void      shim_env_destroy(ShimEnv* env);
uint32_t  shim_env_card_count(const ShimEnv* env);
const char* shim_env_last_error(const ShimEnv* env);

ShimDuel* shim_duel_create(const ShimEnv* env, const ShimDuelConfig* cfg);
ShimDuel* shim_duel_create_from_state(const ShimEnv* env, const ShimStateConfig* cfg);
void      shim_duel_destroy(ShimDuel* duel);

void      shim_duel_step(ShimDuel* duel, ShimStepResult* out);
int32_t   shim_duel_respond(ShimDuel* duel, const uint8_t* resp, uint32_t resp_len);
void      shim_duel_replay(ShimDuel* duel, const uint8_t* const* responses,
                           const uint32_t* resp_lens, uint32_t count, ShimStepResult* out);
uint32_t  shim_duel_query_location(ShimDuel* duel, uint8_t con, uint32_t loc,
                                   uint32_t flags, const uint8_t** out_buf);
uint32_t  shim_duel_query_field(ShimDuel* duel, const uint8_t** out_buf);

#ifdef __cplusplus
}
#endif
