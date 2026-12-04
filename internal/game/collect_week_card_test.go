package game

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"lastwar-client/internal/session"
	"lastwar-client/internal/sfs"
)

// weekCardTestBuildings are a ready building of each kind the current-card gate tells apart, each
// with its bId as uuid: a non-season line, a Season 1 farm and card farm (ProductLineBuilds), the
// Season 6 family and the Season 7 family (the current card's only).
var weekCardTestBuildings = []int32{
	BuildingFarmland, BuildingSeason1Farm1, BuildingSeason1FarmCard,
	BuildingSporeFactory1, BuildingSporeFactory2, BuildingSporeFactory3, BuildingSporeFactory4, BuildingSporeFactoryCard,
	BuildingSeason7Fountain1, BuildingSeason7Fountain2, BuildingSeason7Fountain3, BuildingSeason7Fountain4, BuildingSeason7FountainWC,
}

func weekCardReady(now time.Time) []Building {
	var out []Building
	for _, bid := range weekCardTestBuildings {
		out = append(out, productionBuilding(int64(bid), bid, 1, now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour)))
	}
	return out
}

// weekCardInit is an init with a tomorrow, the given playerServerSeasonInfo (none when nil) and
// activity entries, and an HQ at level 30 among its buildings (the 228 rows need HQ 4).
func weekCardInit(now time.Time, season *sfs.SFSObject, acts ...*sfs.SFSObject) *Init {
	in := weekCardInitNoDay(now, season, acts...)
	in.Raw.PutLong("tomorrow", now.Add(time.Hour).Unix())
	return in
}

// weekCardInitNoDay is weekCardInit without init tomorrow.
func weekCardInitNoDay(now time.Time, season *sfs.SFSObject, acts ...*sfs.SFSObject) *Init {
	raw := sfs.NewSFSObject()
	if season != nil {
		raw.PutSFSObject("playerServerSeasonInfo", season)
	}
	if len(acts) > 0 {
		arr := sfs.NewSFSArray()
		for _, a := range acts {
			arr.AddSFSObject(a)
		}
		raw.PutSFSArray("activity", arr)
	}
	return &Init{Raw: raw, Buildings: append(weekCardReady(now), NewTestBuilding(1, activityHQBuildingID, 30))}
}

func readyBIds(conn *session.GameConn, in *Init, now time.Time) []int32 {
	var out []int32
	for _, b := range readyBuildings(conn, weekCardReady(now), in, now) {
		out = append(out, b.BId())
	}
	return out
}

func TestWeekCardOnlyFarmsAreTheSeason6And7Families(t *testing.T) {
	var gated []int32
	for _, id := range productionLineIDs {
		if weekCardOnlyFarm(id) {
			gated = append(gated, id)
		} else if !productLineBuilds[id] {
			t.Errorf("%d is collected but neither in ProductLineBuilds nor a season_weekcard farm", id)
		}
	}
	want := []int32{842000, 843000, 844000, 845000, 846000, 853000, 854000, 855000, 856000, 857000}
	slices.Sort(gated)
	if !slices.Equal(gated, want) {
		t.Errorf("week-card-only farms = %v, want %v", gated, want)
	}
	for id := range productLineBuilds {
		if _, ok := collectCmdFor(id); !ok {
			t.Errorf("ProductLineBuilds entry %d has no collect command", id)
		}
	}
	if len(productLineBuilds) != 36 {
		t.Errorf("productLineBuilds has %d ids, want the 36 of Lua 845's ProductLineBuilds", len(productLineBuilds))
	}
	for card, f := range seasonWeekCardFarms {
		for _, id := range append(slices.Clone(f.farms), f.card) {
			if _, ok := collectCmdFor(id); id != 0 && !ok {
				t.Errorf("season_weekcard %d names %d, which has no collect command", card, id)
			}
		}
		if f.card != 0 && !seasonWeekCardBuildings[f.card] {
			t.Errorf("season_weekcard %d's card farm %d is not in seasonWeekCardBuildings", card, f.card)
		}
	}
}

// TestReadyBuildingsFollowsTheCurrentWeekCard: the Season 6 and 7 families are collected only as
// the current season_weekcard row's farms (GetAllBuildIds, ProductLineManager.lua:57-80, Lua 845),
// the row coming from a valid type-228 activity, else the active season config's week_card. The
// settle gate stays on every week-card farm. 1075 is a Season 6 config (card 10007), 1477 and
// 1569 Season 7 configs (card 10014).
func TestReadyBuildingsFollowsTheCurrentWeekCard(t *testing.T) {
	now := time.Now()
	const day = 24 * time.Hour
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	act := func(id int32) *sfs.SFSObject { return obj("id", id, "startTime", ms(-day), "endTime", ms(40*day)) }
	s6Ended := func(kv ...any) *sfs.SFSObject {
		return obj(append([]any{"seasonId", 6, "seasonConfigId", 1075, "seasonStartTime", ms(-100 * day),
			"seasonSettleTime", ms(-60 * day), "seasonEndTime", ms(-50 * day)}, kv...)...)
	}
	s7 := obj("seasonId", 7, "seasonConfigId", 1569, "seasonStartTime", ms(-day),
		"seasonSettleTime", ms(40*day), "seasonEndTime", ms(50*day))
	s6 := obj("seasonId", 6, "seasonConfigId", 1075, "seasonStartTime", ms(-day),
		"seasonSettleTime", ms(40*day), "seasonEndTime", ms(50*day))
	cases := []struct {
		name string
		in   *Init
		want []int32
		log  string
	}{
		{
			// The Season 6 settle time is past, so 764000 and 857000 stay settle-skipped; the
			// Season 6 family is not card 10014's.
			name: "preview: card 10014 of nextSeasonConfigId",
			in:   weekCardInit(now, s6Ended("nextSeasonPreviewTime", ms(-day), "nextSeasonStartTime", ms(10*day), "nextSeasonConfigId", 1477)),
			want: []int32{10201000, 761000, 853000, 854000, 855000, 856000},
			log:  `weekCard=10014 from="lw_season 1477 (mode 3)"`,
		},
		{
			name: "Season 7: card 10014 of activity 1201008",
			in:   weekCardInit(now, s7, act(1201008)),
			want: []int32{10201000, 761000, 764000, 853000, 854000, 855000, 856000, 857000},
			log:  `weekCard=10014 from="activity 1201008"`,
		},
		{
			name: "Season 7 without the activity: card 10014 of lw_season 1569",
			in:   weekCardInit(now, s7),
			want: []int32{10201000, 761000, 764000, 853000, 854000, 855000, 856000, 857000},
			log:  `weekCard=10014 from="lw_season 1569 (mode 1)"`,
		},
		{
			// The halt keeps the Season 6 config; its settle time is past, so 846000 stays
			// settle-skipped while 842000-845000 are collected.
			name: "Season 6 halt: card 10007 of seasonConfigId",
			in:   weekCardInit(now, s6Ended()),
			want: []int32{10201000, 761000, 842000, 843000, 844000, 845000},
			log:  `weekCard=10007 from="lw_season 1075 (mode 2)"`,
		},
		{
			// 1200111's condition_giftbag swaps card 10007 for 10013, which names the same farms.
			name: "Season 6: card 10013 of activity 1200111",
			in:   weekCardInit(now, s6, act(1200111)),
			want: []int32{10201000, 761000, 764000, 842000, 843000, 844000, 845000, 846000},
			log:  `weekCard=10013 from="activity 1200111"`,
		},
		{
			// An activity past its show window is not valid (GetValidType), so the Season 6 card
			// activity left in the list yields to the config.
			name: "an activity that has ended is not valid",
			in:   weekCardInit(now, s7, obj("id", 1200111, "startTime", ms(-30*day), "endTime", ms(-day))),
			want: []int32{10201000, 761000, 764000, 853000, 854000, 855000, 856000, 857000},
			log:  `weekCard=10014 from="lw_season 1569 (mode 1)"`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf := captureVisitorLog(t)
			if got := readyBIds(nil, c.in, now); !slices.Equal(got, c.want) {
				t.Errorf("ready = %v, want %v", got, c.want)
			}
			if !strings.Contains(buf.String(), c.log) {
				t.Errorf("log missing %q:\n%s", c.log, buf.String())
			}
			if strings.Contains(buf.String(), "level=WARN") {
				t.Errorf("unexpected Warn:\n%s", buf.String())
			}
		})
	}
}

// TestReadyBuildingsKeepsEveryFamilyWhenTheCardIsUnknown: when the current card row can't be
// read, every family is collected as before the gate, with exactly one Warn per run (DECISIONS
// D2). No settle time is set, so nothing is settle-skipped.
func TestReadyBuildingsKeepsEveryFamilyWhenTheCardIsUnknown(t *testing.T) {
	now := time.Now()
	const day = 24 * time.Hour
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	seasonConfigTable[2_000_000] = seasonConfigRow{season: 7, typ: 4, weekCard: 10099}
	t.Cleanup(func() { delete(seasonConfigTable, 2_000_000) })
	inSeason := func(cfg int) *sfs.SFSObject {
		return obj("seasonId", 7, "seasonConfigId", cfg, "seasonStartTime", ms(-day), "seasonEndTime", ms(50*day))
	}
	noTomorrow := weekCardInitNoDay(now, inSeason(1569), obj("id", 1200111, "startTime", ms(-day), "endTime", ms(40*day)))
	cases := map[string]struct {
		in     *Init
		reason string
	}{
		"no season info": {weekCardInit(now, nil), "init has no playerServerSeasonInfo"},
		"preview without nextSeasonConfigId": {weekCardInit(now, obj("seasonId", 6, "seasonConfigId", 1075,
			"seasonStartTime", ms(-100*day), "seasonEndTime", ms(-50*day),
			"nextSeasonPreviewTime", ms(-day), "nextSeasonStartTime", ms(10*day))), "makes no season config active (mode 3)"},
		"off season":                  {weekCardInit(now, obj("seasonId", 0, "seasonConfigId", 1075)), "makes no season config active (mode 0)"},
		"config not in lw_season":     {weekCardInit(now, inSeason(999999)), "lacks the active season config 999999"},
		"config without a week_card":  {weekCardInit(now, inSeason(1)), "lw_season 1 (mode 1) has no week_card"},
		"card not in the copied list": {weekCardInit(now, inSeason(2_000_000)), "season_weekcard row 10099"},
		"giftbag swap without a day":  {noTomorrow, "activity 1200111 has a condition_giftbag card swap"},
		// GetOneOpenActivityByType walks the list unordered, so either card could be the client's.
		"two valid activities, two cards": {weekCardInit(now, inSeason(1569),
			obj("id", 1200111, "startTime", ms(-day), "endTime", ms(40*day)),
			obj("id", 1201008, "startTime", ms(-day), "endTime", ms(40*day))),
			"valid week-card activities (228) 1200111 and 1201008 name different cards (10013, 10014)"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			buf := captureVisitorLog(t)
			if got := readyBIds(nil, c.in, now); !slices.Equal(got, weekCardTestBuildings) {
				t.Errorf("ready = %v, want every building %v", got, weekCardTestBuildings)
			}
			if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
				t.Errorf("%d Warns, want 1:\n%s", n, buf.String())
			}
			if !strings.Contains(buf.String(), "current season week card unknown") || !strings.Contains(buf.String(), c.reason) {
				t.Errorf("Warn without %q:\n%s", c.reason, buf.String())
			}
		})
	}
}

// Without a Season 6 or 7 farm the card is never read: no Warn and no card log.
func TestReadyBuildingsReadsNoCardWithoutASeasonFarm(t *testing.T) {
	now := time.Now()
	buf := captureVisitorLog(t)
	in := &Init{Raw: obj("tomorrow", now.Add(time.Hour).Unix())}
	farm := productionBuilding(1, BuildingFarmland, 1, now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour))
	s1 := productionBuilding(2, BuildingSeason1Farm1, 1, now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour))
	if got := readyBuildings(nil, []Building{farm, s1}, in, now); len(got) != 2 {
		t.Errorf("ready = %d buildings, want 2", len(got))
	}
	if strings.Contains(buf.String(), "week card") {
		t.Errorf("the card was read:\n%s", buf.String())
	}
}

// TestSeasonActiveConfigID follows SeasonInfoTemplate:__init's mode block (SeasonInfoTemplate.lua:
// 26-71, Lua 845) branch by branch, including its gaps at now == nextSeasonPreviewTime.
func TestSeasonActiveConfigID(t *testing.T) {
	const now = int64(1_000_000)
	base := func(kv ...any) *sfs.SFSObject {
		return obj(append([]any{"seasonConfigId", 11, "nextSeasonConfigId", 22}, kv...)...)
	}
	withOpen := func(open bool) *sfs.SFSObject {
		p := base()
		p.PutBool("open", open)
		return p
	}
	cases := []struct {
		name string
		p    *sfs.SFSObject
		id   int64
		mode int
	}{
		{"before the start", base("seasonStartTime", now+1, "seasonEndTime", now+2), 0, 1},
		{"in season", base("seasonStartTime", now-1, "seasonEndTime", now+1), 11, 1},
		{"halt", base("seasonStartTime", now-2, "seasonEndTime", now), 11, 2},
		{"halt before the preview", base("seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now+1, "nextSeasonStartTime", now+2), 11, 2},
		{"halt at the preview time", base("seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now, "nextSeasonStartTime", now+2), 11, 2},
		{"preview", base("seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now-1, "nextSeasonStartTime", now+2), 22, 3},
		{"past the next start", base("seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now-1, "nextSeasonStartTime", now), 22, 3},
		{"halt with only a preview time", base("seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now-1), 11, 2},
		{"preview without nextSeasonConfigId", obj("seasonConfigId", 11, "seasonStartTime", now-3, "seasonEndTime", now-2,
			"nextSeasonPreviewTime", now-1, "nextSeasonStartTime", now+2), 0, 3},
		{"zero times are present", base("seasonStartTime", int64(0), "seasonEndTime", int64(0)), 11, 2},
		{"times as strings", base("seasonStartTime", "999999", "seasonEndTime", "1000001"), 11, 1},
		{"no season times, before the preview", base("nextSeasonPreviewTime", now+1, "nextSeasonStartTime", now+2), 0, 0},
		{"no season times, at the preview time", base("nextSeasonPreviewTime", now, "nextSeasonStartTime", now+2), 0, 0},
		{"no season times, preview", base("nextSeasonPreviewTime", now-1, "nextSeasonStartTime", now+2), 22, 3},
		{"no season times, past the next start", base("nextSeasonPreviewTime", now-2, "nextSeasonStartTime", now-1), 22, 3},
		{"open", withOpen(true), 11, 1},
		{"open as 0 (Lua truthy)", base("open", 0), 11, 1},
		{"closed", withOpen(false), 0, 0},
		{"no times, no open", base(), 0, 0},
	}
	for _, c := range cases {
		if id, mode := seasonActiveConfigID(c.p, now); id != c.id || mode != c.mode {
			t.Errorf("%s: seasonActiveConfigID = (%d, %d), want (%d, %d)", c.name, id, mode, c.id, c.mode)
		}
	}
}

// TestCollectCoreSkipsOldSeasonFarmsInSeason7 runs the core collect in Season 7 with the week-card
// activity 1201008 open (card 10014) and a Season 6 farm and card farm still standing: only the
// Farmland and the Season 7 farms get building.production.collect. Before the gate, the Season 6
// farm was collected and the card farm passed the settle gate on the Season 7 settle time.
func TestCollectCoreSkipsOldSeasonFarmsInSeason7(t *testing.T) {
	client, server := session.NewPipeGameConnPair(t)
	now := time.Now()
	const day = 24 * time.Hour
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	raw := obj(
		"tomorrow", now.Add(time.Hour).Unix(),
		"allianceNewMail", 0,
		"user", obj("uid", "1001"),
		"vip", obj("vipInfo", obj("loginScoreState", 1, "everyDayReward", 0, "endTime", now.Add(24*time.Hour).Unix())),
		"playerServerSeasonInfo", obj("seasonId", 7, "seasonConfigId", 1569, "seasonStartTime", ms(-day),
			"seasonSettleTime", ms(40*day), "seasonEndTime", ms(50*day)),
		"activity", []*sfs.SFSObject{obj("id", 1201008, "startTime", ms(-day), "endTime", ms(40*day))},
	)
	ready := func(uuid int64, bid int32) Building {
		return productionBuilding(uuid, bid, 1, now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour))
	}
	in := &Init{Raw: raw, Buildings: []Building{
		ready(11, BuildingFarmland), ready(12, BuildingSporeFactory4), ready(13, BuildingSporeFactoryCard),
		ready(14, BuildingSeason7Fountain1), ready(15, BuildingSeason7FountainWC), NewTestBuilding(16, activityHQBuildingID, 30),
	}}
	srv := serveScripted(server, func(msg *session.ExtensionMessage) (string, *sfs.SFSObject) {
		switch msg.Cmd {
		case "chat.get.system.mails":
			return "push.chat.get.system.mails", nil
		case "al.show.help":
			return "", obj("helpArr", []*sfs.SFSObject{})
		case "building.production.collect":
			return "", obj("status", 1)
		}
		return "", nil
	})
	if err := collectCore(client, in); err != nil {
		t.Fatalf("collectCore() = %v, want nil", err)
	}
	var collected []int64
	for _, m := range srv.requests("building.production.collect") {
		collected = append(collected, m.Params.GetLong("uuid"))
	}
	if !slices.Equal(collected, []int64{11, 14, 15}) {
		t.Errorf("collected uuids = %v, want [11 14 15] (Farmland and the Season 7 farms)", collected)
	}
}

// The gate's farm list covers each season_weekcard family exactly once per card pair.
func TestSeasonWeekCardFarmsPairs(t *testing.T) {
	for old, swap := range map[int32]int32{10002: 10008, 10003: 10009, 10004: 10010, 10005: 10011, 10006: 10012, 10007: 10013} {
		a, b := seasonWeekCardFarms[old], seasonWeekCardFarms[swap]
		if a.card != b.card || !slices.Equal(a.farms, b.farms) || a.card == 0 {
			t.Errorf("season_weekcard %d = %+v and %d = %+v, want the same farms", old, a, swap, b)
		}
	}
	cards := map[int32]bool{}
	for _, f := range seasonWeekCardFarms {
		if f.card != 0 {
			cards[f.card] = true
		}
	}
	if !maps.Equal(cards, seasonWeekCardBuildings) {
		t.Errorf("card farms %v, seasonWeekCardBuildings %v", cards, seasonWeekCardBuildings)
	}
}
