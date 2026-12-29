#include "shim.h"

#include <sqlite3.h>
#include "ocgapi.h"
#include "ocgapi_constants.h"
#include "lua.h"
#include "lauxlib.h"

#include <chrono>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <mutex>
#include <shared_mutex>
#include <string>
#include <unordered_map>
#include <vector>

namespace fs = std::filesystem;

namespace {

struct PreloadedCard {
    uint32_t code = 0;
    uint32_t alias = 0;
    uint16_t setcodes[5] = {0, 0, 0, 0, 0};
    uint32_t type = 0;
    uint32_t level = 0;
    uint32_t attribute = 0;
    uint64_t race = 0;
    int32_t  attack = 0;
    int32_t  defense = 0;
    uint32_t lscale = 0;
    uint32_t rscale = 0;
    uint32_t link_marker = 0;
};

static bool read_file_strip_bom(const fs::path& p, std::vector<char>& out) {
    std::ifstream ifs(p, std::ios::binary | std::ios::ate);
    if (!ifs.is_open()) {
        return false;
    }
    const std::streamsize sz = ifs.tellg();
    if (sz < 0) {
        return false;
    }
    ifs.seekg(0, std::ios::beg);
    out.resize(static_cast<size_t>(sz));
    if (sz > 0 && !ifs.read(out.data(), sz)) {
        out.clear();
        return false;
    }
    if (out.size() >= 3 &&
        static_cast<unsigned char>(out[0]) == 0xEF &&
        static_cast<unsigned char>(out[1]) == 0xBB &&
        static_cast<unsigned char>(out[2]) == 0xBF) {
        out.erase(out.begin(), out.begin() + 3);
    }
    return !out.empty();
}

static int lua_bytecode_writer(lua_State*, const void* p, size_t sz, void* ud) {
    auto* out = static_cast<std::vector<char>*>(ud);
    if (p && sz > 0) {
        const auto* bytes = static_cast<const char*>(p);
        out->insert(out->end(), bytes, bytes + sz);
    }
    return 0;
}

static bool is_prompt_msg(uint8_t msg_type) {
    switch (msg_type) {
        case MSG_SELECT_BATTLECMD:
        case MSG_SELECT_IDLECMD:
        case MSG_SELECT_EFFECTYN:
        case MSG_SELECT_YESNO:
        case MSG_SELECT_OPTION:
        case MSG_SELECT_CARD:
        case MSG_SELECT_CHAIN:
        case MSG_SELECT_PLACE:
        case MSG_SELECT_POSITION:
        case MSG_SELECT_TRIBUTE:
        case MSG_SORT_CHAIN:
        case MSG_SELECT_COUNTER:
        case MSG_SELECT_SUM:
        case MSG_SELECT_DISFIELD:
        case MSG_SORT_CARD:
        case MSG_SELECT_UNSELECT_CARD:
        case MSG_ROCK_PAPER_SCISSORS:
        case MSG_ANNOUNCE_RACE:
        case MSG_ANNOUNCE_ATTRIB:
        case MSG_ANNOUNCE_CARD:
        case MSG_ANNOUNCE_NUMBER:
            return true;
        default:
            return false;
    }
}

static void splitmix_seed(uint64_t seed[4]) {
    if (seed[0] != 0 || seed[1] != 0 || seed[2] != 0 || seed[3] != 0) {
        return;
    }
    uint64_t x = 0x9E3779B97F4A7C15ULL;
    for (int i = 0; i < 4; ++i) {
        x += 0x9E3779B97F4A7C15ULL;
        uint64_t z = x;
        z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9ULL;
        z = (z ^ (z >> 27)) * 0x94D049BB133111EBULL;
        seed[i] = z ^ (z >> 31);
        if (seed[i] == 0) {
            seed[i] = static_cast<uint64_t>(i + 1);
        }
    }
}

} // namespace

struct ShimEnv {
    std::unordered_map<uint32_t, PreloadedCard> cards;
    std::unordered_map<std::string, fs::path> script_paths;
    mutable std::shared_mutex script_mu;
    mutable std::unordered_map<std::string, std::vector<char>> script_cache;
    mutable std::mutex compiler_mu;
    mutable lua_State* compiler_L = nullptr;
    std::string last_error;

    ~ShimEnv() {
        if (compiler_L) {
            lua_close(compiler_L);
            compiler_L = nullptr;
        }
    }

    // Precompile Lua source text into stripped Lua 5.4 bytecode once per script so
    // shadow duel creation skips lexing/parsing on every determinization.
    std::vector<char> compile_to_bytecode(const std::string& name, std::vector<char> src) const {
        if (src.empty() || src[0] == LUA_SIGNATURE[0]) {
            return src;
        }
        std::lock_guard<std::mutex> lock(compiler_mu);
        if (!compiler_L) {
            compiler_L = luaL_newstate();
            if (!compiler_L) {
                return src;
            }
        }
        if (luaL_loadbufferx(compiler_L, src.data(), src.size(), name.c_str(), "t") == LUA_OK) {
            std::vector<char> bc;
            bc.reserve(src.size());
            if (lua_dump(compiler_L, lua_bytecode_writer, &bc, 1) == 0 && !bc.empty()) {
                lua_pop(compiler_L, 1);
                return bc;
            }
        }
        lua_pop(compiler_L, 1);
        return src;
    }

    bool get_script_bytes(const char* name, const char*& out_data, uint32_t& out_len) const {
        if (!name || !*name) {
            return false;
        }
        std::string key(name);
        // Strip leading "./" or "script/" prefixes if passed.
        if (key.rfind("./", 0) == 0) {
            key.erase(0, 2);
        }
        {
            std::shared_lock<std::shared_mutex> rl(script_mu);
            auto it = script_cache.find(key);
            if (it != script_cache.end()) {
                if (it->second.empty()) {
                    return false;
                }
                out_data = it->second.data();
                out_len = static_cast<uint32_t>(it->second.size());
                return true;
            }
        }

        // Look up path in immutable script_paths map.
        auto pit = script_paths.find(key);
        if (pit == script_paths.end()) {
            // Try basename fallback.
            auto slash = key.find_last_of("/\\");
            if (slash != std::string::npos) {
                pit = script_paths.find(key.substr(slash + 1));
            }
        }

        std::vector<char> loaded;
        if (pit != script_paths.end()) {
            if (read_file_strip_bom(pit->second, loaded)) {
                loaded = compile_to_bytecode(key, std::move(loaded));
            }
        }

        std::unique_lock<std::shared_mutex> wl(script_mu);
        auto [it, inserted] = script_cache.emplace(std::move(key), std::move(loaded));
        if (it->second.empty()) {
            return false;
        }
        out_data = it->second.data();
        out_len = static_cast<uint32_t>(it->second.size());
        return true;
    }
};

struct ShimDuel {
    const ShimEnv* env = nullptr;
    OCG_Duel handle = nullptr;
    std::vector<uint8_t> msg_buf;
    std::string last_log_error;
};

static void shim_card_reader(void* payload, uint32_t code, OCG_CardData* data) {
    if (!data) {
        return;
    }
    std::memset(data, 0, sizeof(OCG_CardData));
    const auto* env = static_cast<const ShimEnv*>(payload);
    if (!env) {
        return;
    }
    auto it = env->cards.find(code);
    if (it == env->cards.end()) {
        return;
    }
    const PreloadedCard& c = it->second;
    data->code = c.code;
    data->alias = c.alias;
    data->setcodes = c.setcodes[0] != 0 ? const_cast<uint16_t*>(c.setcodes) : nullptr;
    data->type = c.type;
    data->level = c.level;
    data->attribute = c.attribute;
    data->race = c.race;
    data->attack = c.attack;
    data->defense = c.defense;
    data->lscale = c.lscale;
    data->rscale = c.rscale;
    data->link_marker = c.link_marker;
}

static int shim_script_reader(void* payload, OCG_Duel duel, const char* name) {
    const auto* env = static_cast<const ShimEnv*>(payload);
    if (!env || !duel || !name) {
        return 0;
    }
    const char* bytes = nullptr;
    uint32_t len = 0;
    if (!env->get_script_bytes(name, bytes, len)) {
        return 0;
    }
    return OCG_LoadScript(duel, bytes, len, name);
}

static void shim_log_handler(void* payload, const char* msg, int type) {
    auto* d = static_cast<ShimDuel*>(payload);
    if (d && msg && type == OCG_LOG_TYPE_ERROR) {
        d->last_log_error = msg;
    }
}

extern "C" {

ShimEnv* shim_env_create(const char* cards_cdb_path, const char* scripts_dir, const char* fallback_dir) {
    auto* env = new (std::nothrow) ShimEnv();
    if (!env) {
        return nullptr;
    }
    if (!cards_cdb_path || !scripts_dir) {
        env->last_error = "null cards_cdb_path or scripts_dir";
        return env;
    }

    sqlite3* db = nullptr;
    if (sqlite3_open_v2(cards_cdb_path, &db, SQLITE_OPEN_READONLY, nullptr) != SQLITE_OK) {
        env->last_error = db ? sqlite3_errmsg(db) : "sqlite3_open_v2 failed";
        if (db) {
            sqlite3_close(db);
        }
        return env;
    }

    const char* sql = "SELECT id,alias,setcode,type,atk,def,level,race,attribute FROM datas;";
    sqlite3_stmt* stmt = nullptr;
    if (sqlite3_prepare_v2(db, sql, -1, &stmt, nullptr) != SQLITE_OK) {
        env->last_error = sqlite3_errmsg(db);
        sqlite3_close(db);
        return env;
    }

    env->cards.reserve(20000);
    for (int rc = sqlite3_step(stmt); rc != SQLITE_DONE; rc = sqlite3_step(stmt)) {
        if (rc != SQLITE_ROW) {
            env->last_error = sqlite3_errmsg(db);
            sqlite3_finalize(stmt);
            sqlite3_close(db);
            return env;
        }
        PreloadedCard c;
        c.code = static_cast<uint32_t>(sqlite3_column_int64(stmt, 0));
        c.alias = static_cast<uint32_t>(sqlite3_column_int64(stmt, 1));
        const uint64_t raw_sc = static_cast<uint64_t>(sqlite3_column_int64(stmt, 2));
        int sc_idx = 0;
        for (int i = 0; i < 4; ++i) {
            const uint16_t sc = static_cast<uint16_t>((raw_sc >> (i * 16)) & 0xffffu);
            if (sc != 0) {
                c.setcodes[sc_idx++] = sc;
            }
        }
        c.setcodes[sc_idx] = 0;
        c.type = static_cast<uint32_t>(sqlite3_column_int64(stmt, 3));
        c.attack = sqlite3_column_int(stmt, 4);
        c.defense = sqlite3_column_int(stmt, 5);
        if (c.type & TYPE_LINK) {
            c.link_marker = static_cast<uint32_t>(c.defense);
            c.defense = 0;
        }
        const uint32_t raw_lv = static_cast<uint32_t>(sqlite3_column_int64(stmt, 6));
        c.level = raw_lv & 0xffu;
        c.lscale = (raw_lv >> 24) & 0xffu;
        c.rscale = (raw_lv >> 16) & 0xffu;
        c.race = static_cast<uint64_t>(sqlite3_column_int64(stmt, 7));
        c.attribute = static_cast<uint32_t>(sqlite3_column_int64(stmt, 8));

        env->cards.emplace(c.code, c);
    }
    sqlite3_finalize(stmt);
    sqlite3_close(db);

    // Index script filenames in priority order: root, official, unofficial, skill, rush.
    std::error_code ec;
    const fs::path base(scripts_dir);
    if (!fs::exists(base, ec)) {
        env->last_error = std::string("scripts_dir missing: ") + scripts_dir;
        return env;
    }

    auto register_dir = [&](const fs::path& dir, bool preload_all) {
        if (!fs::exists(dir, ec) || !fs::is_directory(dir, ec)) {
            return;
        }
        for (const auto& entry : fs::directory_iterator(dir, ec)) {
            if (!entry.is_regular_file(ec)) {
                continue;
            }
            const auto& p = entry.path();
            if (p.extension() != ".lua") {
                continue;
            }
            std::string fname = p.filename().string();
            if (!env->script_paths.try_emplace(fname, p).second) {
                continue;
            }
            if (preload_all) {
                std::vector<char> bytes;
                if (read_file_strip_bom(p, bytes)) {
                    bytes = env->compile_to_bytecode(fname, std::move(bytes));
                    env->script_cache.try_emplace(fname, std::move(bytes));
                }
            }
        }
    };

    // Match the indexer's overlay order when simulating a live EDOProMod board.
    auto register_tree = [&](const fs::path& root) {
        register_dir(root, true);
        register_dir(root / "official", false);
        register_dir(root / "unofficial", false);
        register_dir(root / "skill", false);
        register_dir(root / "rush", false);
    };
    register_tree(base);
    if (fallback_dir && *fallback_dir) {
        register_tree(fs::path(fallback_dir));
    }

    return env;
}

void shim_env_destroy(ShimEnv* env) {
    delete env;
}

uint32_t shim_env_card_count(const ShimEnv* env) {
    if (!env) {
        return 0;
    }
    return static_cast<uint32_t>(env->cards.size());
}

const char* shim_env_last_error(const ShimEnv* env) {
    if (!env || env->last_error.empty()) {
        return nullptr;
    }
    return env->last_error.c_str();
}

ShimDuel* shim_duel_create(const ShimEnv* env, const ShimDuelConfig* cfg) {
    if (!env || !cfg || !env->last_error.empty()) {
        return nullptr;
    }

    auto* d = new (std::nothrow) ShimDuel();
    if (!d) {
        return nullptr;
    }
    d->env = env;
    d->msg_buf.reserve(4096);

    OCG_DuelOptions opts{};
    for (int i = 0; i < 4; ++i) {
        opts.seed[i] = cfg->seed[i];
    }
    splitmix_seed(opts.seed);

    opts.flags = cfg->flags != 0 ? cfg->flags : static_cast<uint64_t>(DUEL_MODE_MR5);
    opts.team1.startingLP = cfg->lp[0] != 0 ? cfg->lp[0] : 8000u;
    opts.team1.startingDrawCount = cfg->start_hand[0] != 0 ? cfg->start_hand[0] : 5u;
    opts.team1.drawCountPerTurn = cfg->draw_count[0] != 0 ? cfg->draw_count[0] : 1u;

    opts.team2.startingLP = cfg->lp[1] != 0 ? cfg->lp[1] : 8000u;
    opts.team2.startingDrawCount = cfg->start_hand[1] != 0 ? cfg->start_hand[1] : 5u;
    opts.team2.drawCountPerTurn = cfg->draw_count[1] != 0 ? cfg->draw_count[1] : 1u;

    opts.cardReader = shim_card_reader;
    opts.payload1 = const_cast<ShimEnv*>(env);
    opts.scriptReader = shim_script_reader;
    opts.payload2 = const_cast<ShimEnv*>(env);
    opts.logHandler = shim_log_handler;
    opts.payload3 = d;
    opts.cardReaderDone = nullptr;
    opts.payload4 = nullptr;
    opts.enableUnsafeLibraries = 0;

    OCG_Duel raw = nullptr;
    const int rc = OCG_CreateDuel(&raw, &opts);
    if (rc != OCG_DUEL_CREATION_SUCCESS || !raw) {
        delete d;
        return nullptr;
    }
    d->handle = raw;

    // Bootstrap global EDOPro Lua scripts before inserting cards.
    if (!shim_script_reader(const_cast<ShimEnv*>(env), raw, "constant.lua") ||
        !shim_script_reader(const_cast<ShimEnv*>(env), raw, "utility.lua")) {
        OCG_DestroyDuel(raw);
        delete d;
        return nullptr;
    }

    for (uint8_t p = 0; p < 2; ++p) {
        if (cfg->main_deck[p] && cfg->main_count[p] > 0) {
            // Insert in reverse order so main_deck[p][0] is popped first as top of deck.
            for (int64_t i = static_cast<int64_t>(cfg->main_count[p]) - 1; i >= 0; --i) {
                OCG_NewCardInfo info{};
                info.team = p;
                info.duelist = 0;
                info.code = cfg->main_deck[p][i];
                info.con = p;
                info.loc = LOCATION_DECK;
                info.seq = 0;
                info.pos = POS_FACEDOWN_DEFENSE;
                OCG_DuelNewCard(raw, &info);
            }
        }
        if (cfg->extra_deck[p] && cfg->extra_count[p] > 0) {
            for (int64_t i = static_cast<int64_t>(cfg->extra_count[p]) - 1; i >= 0; --i) {
                OCG_NewCardInfo info{};
                info.team = p;
                info.duelist = 0;
                info.code = cfg->extra_deck[p][i];
                info.con = p;
                info.loc = LOCATION_EXTRA;
                info.seq = 0;
                info.pos = POS_FACEDOWN_DEFENSE;
                OCG_DuelNewCard(raw, &info);
            }
        }
    }

    OCG_StartDuel(raw);
    return d;
}

ShimDuel* shim_duel_create_from_state(const ShimEnv* env, const ShimStateConfig* cfg) {
    if (!env || !cfg || !env->last_error.empty()) {
        return nullptr;
    }

    auto* d = new (std::nothrow) ShimDuel();
    if (!d) {
        return nullptr;
    }
    d->env = env;
    d->msg_buf.reserve(4096);

    OCG_DuelOptions opts{};
    for (int i = 0; i < 4; ++i) {
        opts.seed[i] = cfg->seed[i];
    }
    splitmix_seed(opts.seed);

    opts.flags = cfg->flags != 0 ? cfg->flags : static_cast<uint64_t>(DUEL_MODE_MR5);
    // startingDrawCount = 0 so OCG_StartDuel does not alter reconstructed hands.
    // drawCountPerTurn = 1 so Turn 2+ draws normally (DUEL_MODE_MR5 skips Turn 1 draw).
    opts.team1.startingLP = cfg->lp[0] != 0 ? cfg->lp[0] : 8000u;
    opts.team1.startingDrawCount = 0u;
    opts.team1.drawCountPerTurn = 1u;

    opts.team2.startingLP = cfg->lp[1] != 0 ? cfg->lp[1] : 8000u;
    opts.team2.startingDrawCount = 0u;
    opts.team2.drawCountPerTurn = 1u;

    opts.cardReader = shim_card_reader;
    opts.payload1 = const_cast<ShimEnv*>(env);
    opts.scriptReader = shim_script_reader;
    opts.payload2 = const_cast<ShimEnv*>(env);
    opts.logHandler = shim_log_handler;
    opts.payload3 = d;
    opts.cardReaderDone = nullptr;
    opts.payload4 = nullptr;
    opts.enableUnsafeLibraries = 0;

    OCG_Duel raw = nullptr;
    const int rc = OCG_CreateDuel(&raw, &opts);
    if (rc != OCG_DUEL_CREATION_SUCCESS || !raw) {
        delete d;
        return nullptr;
    }
    d->handle = raw;

    // Bootstrap global EDOPro Lua scripts before inserting cards.
    if (!shim_script_reader(const_cast<ShimEnv*>(env), raw, "constant.lua") ||
        !shim_script_reader(const_cast<ShimEnv*>(env), raw, "utility.lua")) {
        OCG_DestroyDuel(raw);
        delete d;
        return nullptr;
    }

    if (cfg->cards && cfg->card_count > 0) {
        // 1. Insert LOCATION_DECK and LOCATION_EXTRA in reverse order so index 0 is top of deck.
        for (int64_t i = static_cast<int64_t>(cfg->card_count) - 1; i >= 0; --i) {
            const ShimPlacedCard& pc = cfg->cards[i];
            if (pc.code == 0 || env->cards.find(pc.code) == env->cards.end()) {
                continue;
            }
            if (pc.loc != LOCATION_DECK && pc.loc != LOCATION_EXTRA) {
                continue;
            }
            OCG_NewCardInfo info{};
            info.team = pc.owner & 0x1u;
            info.duelist = 0;
            info.code = pc.code;
            info.con = pc.con & 0x1u;
            info.loc = pc.loc;
            info.seq = 0;
            info.pos = pc.pos != 0 ? pc.pos : POS_FACEDOWN_DEFENSE;
            OCG_DuelNewCard(raw, &info);
        }

        // 2. Insert MZone, SZone, Hand, Grave, Removed in forward order with exact coordinates.
        for (uint32_t i = 0; i < cfg->card_count; ++i) {
            const ShimPlacedCard& pc = cfg->cards[i];
            if (pc.code == 0 || env->cards.find(pc.code) == env->cards.end()) {
                continue;
            }
            if (pc.loc == LOCATION_DECK || pc.loc == LOCATION_EXTRA) {
                continue;
            }
            if (pc.loc == LOCATION_MZONE && pc.seq >= 7) {
                continue;
            }
            if (pc.loc == LOCATION_SZONE && pc.seq >= 8) {
                continue;
            }
            uint32_t pos = pc.pos;
            if (pos == 0) {
                if (pc.loc == LOCATION_MZONE) {
                    pos = POS_FACEUP_ATTACK;
                } else if (pc.loc == LOCATION_HAND) {
                    pos = POS_FACEDOWN;
                } else {
                    pos = POS_FACEUP;
                }
            }
            OCG_NewCardInfo info{};
            info.team = pc.owner & 0x1u;
            info.duelist = 0;
            info.code = pc.code;
            info.con = pc.con & 0x1u;
            info.loc = pc.loc;
            info.seq = pc.seq;
            info.pos = pos;
            OCG_DuelNewCard(raw, &info);
        }
    }

    OCG_StartDuel(raw);
    return d;
}

void shim_duel_destroy(ShimDuel* duel) {
    if (!duel) {
        return;
    }
    if (duel->handle) {
        OCG_DestroyDuel(duel->handle);
        duel->handle = nullptr;
    }
    delete duel;
}

void shim_duel_step(ShimDuel* duel, ShimStepResult* out) {
    if (!out) {
        return;
    }
    std::memset(out, 0, sizeof(ShimStepResult));
    out->winner = 0xFF;
    out->status = SHIM_STATUS_ERROR;

    if (!duel || !duel->handle) {
        return;
    }

    duel->msg_buf.clear();
    bool saw_retry = false;
    int status = OCG_DUEL_STATUS_CONTINUE;

    constexpr int kMaxSteps = 16384;
    constexpr size_t kMaxMsgBufBytes = 4 * 1024 * 1024;
    const auto step_deadline = std::chrono::steady_clock::now() + std::chrono::seconds(5);
    int steps = 0;
    while (steps < kMaxSteps) {
        ++steps;
        if ((steps & 63) == 0 && std::chrono::steady_clock::now() >= step_deadline) {
            out->status = SHIM_STATUS_ERROR;
            break;
        }
        status = OCG_DuelProcess(duel->handle);

        uint32_t chunk_len = 0;
        const uint8_t* chunk = static_cast<const uint8_t*>(OCG_DuelGetMessage(duel->handle, &chunk_len));
        if (chunk && chunk_len > 0) {
            const size_t prev = duel->msg_buf.size();
            if (prev + chunk_len > kMaxMsgBufBytes) {
                out->status = SHIM_STATUS_ERROR;
                break;
            }
            duel->msg_buf.resize(prev + chunk_len);
            std::memcpy(duel->msg_buf.data() + prev, chunk, chunk_len);

            // Scan frames inside chunk for MSG_RETRY, MSG_WIN, and final prompt metadata.
            uint32_t off = 0;
            while (off + 4 <= chunk_len) {
                uint32_t frame_len = 0;
                std::memcpy(&frame_len, chunk + off, sizeof(uint32_t));
                off += 4;
                if (frame_len == 0 || off + frame_len > chunk_len) {
                    break;
                }
                const uint8_t msg_type = chunk[off];
                out->last_msg_type = msg_type;
                if (msg_type == MSG_RETRY) {
                    saw_retry = true;
                } else if (msg_type == MSG_WIN && frame_len >= 3) {
                    out->winner = chunk[off + 1];
                    out->win_reason = chunk[off + 2];
                } else if (is_prompt_msg(msg_type) && frame_len >= 2) {
                    out->awaiting_player = chunk[off + 1];
                }
                off += frame_len;
            }
        }

        if (saw_retry) {
            out->status = SHIM_STATUS_RETRY;
            break;
        }
        if (status != OCG_DUEL_STATUS_CONTINUE) {
            out->status = status;
            break;
        }
    }

    if (steps >= kMaxSteps && status == OCG_DUEL_STATUS_CONTINUE && !saw_retry) {
        out->status = SHIM_STATUS_ERROR;
    }

    out->msg_data = duel->msg_buf.empty() ? nullptr : duel->msg_buf.data();
    out->msg_len = static_cast<uint32_t>(duel->msg_buf.size());
}

int32_t shim_duel_respond(ShimDuel* duel, const uint8_t* resp, uint32_t resp_len) {
    if (!duel || !duel->handle) {
        return -1;
    }
    OCG_DuelSetResponse(duel->handle, resp, resp_len);
    return 0;
}

void shim_duel_replay(ShimDuel* duel, const uint8_t* const* responses,
                      const uint32_t* resp_lens, uint32_t count, ShimStepResult* out) {
    if (!out) {
        return;
    }
    shim_duel_step(duel, out);
    for (uint32_t i = 0; i < count; ++i) {
        if (out->status != SHIM_STATUS_AWAITING) {
            return;
        }
        const uint8_t* rptr = responses ? responses[i] : nullptr;
        const uint32_t rlen = resp_lens ? resp_lens[i] : 0;
        if (shim_duel_respond(duel, rptr, rlen) != 0) {
            out->status = SHIM_STATUS_ERROR;
            return;
        }
        shim_duel_step(duel, out);
    }
}

uint32_t shim_duel_query_location(ShimDuel* duel, uint8_t con, uint32_t loc,
                                  uint32_t flags, const uint8_t** out_buf) {
    if (!duel || !duel->handle) {
        if (out_buf) {
            *out_buf = nullptr;
        }
        return 0;
    }
    OCG_QueryInfo info{};
    info.flags = flags;
    info.con = con;
    info.loc = loc;
    info.seq = 0;
    info.overlay_seq = 0;
    uint32_t len = 0;
    void* ptr = OCG_DuelQueryLocation(duel->handle, &len, &info);
    if (out_buf) {
        *out_buf = static_cast<const uint8_t*>(ptr);
    }
    return len;
}

uint32_t shim_duel_query_field(ShimDuel* duel, const uint8_t** out_buf) {
    if (!duel || !duel->handle) {
        if (out_buf) {
            *out_buf = nullptr;
        }
        return 0;
    }
    uint32_t len = 0;
    void* ptr = OCG_DuelQueryField(duel->handle, &len);
    if (out_buf) {
        *out_buf = static_cast<const uint8_t*>(ptr);
    }
    return len;
}

} // extern "C"
