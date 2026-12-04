package game

// tableVersion is the game data table version every generated table (*_gen.go) and every list
// still copied from a table by hand was taken from: tables 40931, live late on 2026-12-03 with Lua
// 847. The Season 7 work was done on 40863 (live earlier that day with Lua 845); 40931 changes no
// row of a table goclient reads, so regenerating from it changed only the version headers.
// The 1.0.371 iOS app (build 922) bundles tables 40589, which lacks Season 7 rows the features
// read (the sign-in calendars, the Alliance Drill, the dig relic blocks and some season configs),
// so these were regenerated from the live dump instead. Each generated file states the version it
// was generated from in its header, and TestGeneratedTablesShareTableVersion holds every header to
// this constant, so a regeneration that skips a generator (the mail groups need LASTWAR_LUA as
// well) fails a plain go test. Regenerate with go generate ./internal/game, with LASTWAR_TABLES and
// LASTWAR_TABLE_VERSION set, and LASTWAR_LUA and LASTWAR_LUA_VERSION for the mail groups; then
// move this constant to the new version (MASTER B73, cov-tables/F14).
const tableVersion = "40931"
