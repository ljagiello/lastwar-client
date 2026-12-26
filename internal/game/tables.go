package game

// tableVersion is the game data table version every generated table (*_gen.go) and every list
// still copied from a table by hand was taken from: tables 41349, live on 2026-12-26. They add the
// Christmas 2026 activities (99205-99211) that 40962 (2026-12-04, Lua 848) lacks. The live Lua had
// moved to 860 by then; 849 to 860 are not audited, and the mail groups' Lua side is still 848.
// The Season 7 work was done on 40863 (2026-12-03, Lua 845).
// The 1.0.371 iOS app (build 922) bundles tables 40589, which lacks Season 7 rows the features
// read (the sign-in calendars, the Alliance Drill, the dig relic blocks and some season configs),
// so these were regenerated from the live dump instead. Each generated file states the version it
// was generated from in its header, and TestGeneratedTablesShareTableVersion holds every header to
// this constant, so a regeneration that skips a generator (the mail groups need LASTWAR_LUA as
// well) fails a plain go test. Regenerate with go generate ./internal/game, with LASTWAR_TABLES and
// LASTWAR_TABLE_VERSION set, and LASTWAR_LUA and LASTWAR_LUA_VERSION for the mail groups; then
// move this constant to the new version (MASTER B73, cov-tables/F14).
const tableVersion = "41349"
