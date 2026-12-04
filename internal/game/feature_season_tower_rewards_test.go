package game

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"lastwar-client/internal/sfs"
)

// seasonTowerStage is a stageList entry (Lua 845 LWSeasonTowerStage.lua:24-35); claimed is the
// stageRewardList string, omitted when empty.
func seasonTowerStage(id int32, floor int64, claimed string) *sfs.SFSObject {
	o := obj("stageId", id, "openTime", evTestNow.Add(-time.Hour).UnixMilli(), "floor", floor)
	if claimed != "" {
		o.PutUtfString("stageRewardList", claimed)
	}
	return o
}

// seasonTowerReply is a season.tower.info reply (Lua 845 LWSeasonTowerManager.lua:91-135) for group
// 7011, running until a day after evTestNow.
func seasonTowerReply(score int64, scoreClaimed string, stages ...*sfs.SFSObject) *sfs.SFSObject {
	o := obj("startTime", evTestNow.Add(-24*time.Hour).UnixMilli(), "endTime", evTestNow.Add(24*time.Hour).UnixMilli(),
		"group", int32(7011), "score", score, "stageList", stages)
	if scoreClaimed != "" {
		o.PutUtfString("scoreRewardList", scoreClaimed)
	}
	return o
}

// seasonTowerS7 answers a tower with score 120 (rewards 50 and 100 reached, index 0 claimed: the
// group tab is due), stage 70112 at floor 25 with floors 10 and 20 claimed (nothing due) and stage
// 70111 at floor 30 with floor 10 claimed (due).
func seasonTowerS7(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
	if cmd == seasonTowerInfoCmd {
		return seasonTowerReply(120, "0", seasonTowerStage(70112, 25, "10;20"), seasonTowerStage(70111, 30, "10"))
	}
	return obj("stageId", p.GetInt("stageId"), "rewardList", "", "rewards", []*sfs.SFSObject{})
}

func TestSeasonTowerClaimsReachedTabs(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, seasonTowerS7)
	if err := runSeasonTowerRewards(conn, evInit(30)); err != nil {
		t.Fatal(err)
	}
	reqs := fake.requests()
	want := []string{seasonTowerInfoCmd, seasonTowerRewardCmd, seasonTowerRewardCmd}
	if !slices.Equal(fake.cmds(), want) {
		t.Fatalf("sent %v, want %v", fake.cmds(), want)
	}
	if keys := reqs[0].Params.Keys(); slices.ContainsFunc(keys, func(k string) bool { return k != "_id" }) {
		t.Errorf("tower info params %v, want none", keys)
	}
	seasonParamIs(t, reqs[1].Params, "stageId", sfs.SFSInt, int32(-1))
	seasonParamIs(t, reqs[2].Params, "stageId", sfs.SFSInt, int32(70111))
}

func TestSeasonTowerDue(t *testing.T) {
	for _, c := range []struct {
		name  string
		info  *sfs.SFSObject
		group int32
		want  []int32
	}{
		{"below the first score and floor", seasonTowerReply(49, "", seasonTowerStage(70111, 9, "")), 7011, nil},
		{"exactly the first score and floor", seasonTowerReply(50, "", seasonTowerStage(70111, 10, "")), 7011, []int32{-1, 70111}},
		{"all reached claimed", seasonTowerReply(100, "0;1", seasonTowerStage(70111, 20, "10;20")), 7011, nil},
		{"a later one unclaimed", seasonTowerReply(100, "1", seasonTowerStage(70111, 20, "20")), 7011, []int32{-1, 70111}},
		{"the last score and floor", seasonTowerReply(9999, seasonTowerAllClaimed(159),
			seasonTowerStage(70111, 2000, seasonTowerFloors(199))), 7011, []int32{-1, 70111}},
		{"everything claimed", seasonTowerReply(9999, seasonTowerAllClaimed(160),
			seasonTowerStage(70111, 2000, seasonTowerFloors(200))), 7011, nil},
		{"stages sorted and once", seasonTowerReply(0, "", seasonTowerStage(70113, 10, ""), seasonTowerStage(70111, 10, ""),
			seasonTowerStage(70113, 10, "")), 7011, []int32{70111, 70113}},
		{"summary group has no score rewards", seasonTowerReply(8000, ""), 7014, nil},
		{"unknown group", seasonTowerReply(8000, "", seasonTowerStage(70111, 10, "")), 9999, []int32{70111}},
		{"unknown stage", seasonTowerReply(0, "", seasonTowerStage(99999, 2000, "")), 7011, nil},
		{"stage without stageId", seasonTowerReply(0, "", obj("floor", int64(2000))), 7011, nil},
		{"claimed list not a string", seasonTowerBadLists(), 7011, nil},
		{"claimed list not numbers", seasonTowerReply(50, "x", seasonTowerStage(70111, 10, "1;y")), 7011, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			score, _ := evNum(c.info, "score")
			got := seasonTowerDue(c.info, c.group, score, evObjects(c.info, "stageList"))
			if !slices.Equal(got, c.want) {
				t.Errorf("due %v, want %v", got, c.want)
			}
		})
	}
}

// seasonTowerAllClaimed is the scoreRewardList "0;1;...;n-1": every score reward but the last.
func seasonTowerAllClaimed(n int) string {
	var s []string
	for i := range n {
		s = append(s, strconv.Itoa(i))
	}
	return strings.Join(s, ";")
}

// seasonTowerFloors is the stageRewardList "10;20;...": the first n floors claimed.
func seasonTowerFloors(n int) string {
	var s []string
	for i := 1; i <= n; i++ {
		s = append(s, strconv.Itoa(i*seasonTowerFloorStep))
	}
	return strings.Join(s, ";")
}

// seasonTowerBadLists is a reached tower whose claimed lists are Int arrays, not strings.
func seasonTowerBadLists() *sfs.SFSObject {
	st := seasonTowerStage(70111, 10, "")
	st.PutIntArray("stageRewardList", []int32{})
	o := seasonTowerReply(50, "", st)
	o.PutIntArray("scoreRewardList", []int32{})
	return o
}

func TestSeasonTowerSkips(t *testing.T) {
	withEvNow(t, evTestNow)
	reply := func(info *sfs.SFSObject) func(string, *sfs.SFSObject) *sfs.SFSObject {
		return func(cmd string, p *sfs.SFSObject) *sfs.SFSObject { return info }
	}
	ended := seasonTowerReply(120, "", seasonTowerStage(70111, 30, ""))
	ended.PutLong("endTime", evTestNow.UnixMilli())
	noScore := obj("startTime", int64(1), "endTime", evTestNow.Add(time.Hour).UnixMilli(), "group", int32(7011),
		"stageList", []*sfs.SFSObject{seasonTowerStage(70111, 30, "")})
	// A summary group opens only the finish-reward view; with no stage open the entrance opens only
	// the preview (Lua 845 LWSeasonTowerManager.lua:244-273, 748-760): no reward window either way.
	summary := seasonTowerReply(120, "", seasonTowerStage(70111, 30, ""))
	summary.PutInt("group", 7014)
	preview := seasonTowerReply(120, "", seasonTowerUnopened(70111, 30, evTestNow.Add(time.Hour)),
		seasonTowerUnopened(70112, 30, evTestNow))
	for name, info := range map[string]*sfs.SFSObject{
		"no tower":                  sfs.NewSFSObject(),
		"score missing":             noScore,
		"tower ended":               ended,
		"no stages":                 seasonTowerReply(120, ""),
		"nothing claimable":         seasonTowerReply(40, "", seasonTowerStage(70111, 9, ""), seasonTowerStage(70112, 20, "20;10")),
		"summary group with stages": summary,
		"no stage open (preview)":   preview,
	} {
		t.Run(name, func(t *testing.T) {
			conn, fake := startEvFake(t, reply(info))
			if err := runSeasonTowerRewards(conn, evInit(30)); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(fake.cmds(), ","); got != seasonTowerInfoCmd {
				t.Errorf("sent %q, want only the tower info", got)
			}
		})
	}
}

// seasonTowerUnopened is a stage whose openTime is at, so it is open only once now > at.
func seasonTowerUnopened(id int32, floor int64, at time.Time) *sfs.SFSObject {
	st := seasonTowerStage(id, floor, "")
	st.PutLong("openTime", at.UnixMilli())
	return st
}

// TestSeasonTowerAnyStageOpen: the client's IsPreview is false once some stage has now > openTime,
// an absent openTime reading as 0 (Lua 845 LWSeasonTowerManager.lua:748-760;
// LWSeasonTowerStage.lua:24-26, 57-60).
func TestSeasonTowerAnyStageOpen(t *testing.T) {
	now := evTestNow.UnixMilli()
	for _, c := range []struct {
		name   string
		stages []*sfs.SFSObject
		want   bool
	}{
		{"opened an hour ago", []*sfs.SFSObject{seasonTowerStage(70111, 0, "")}, true},
		{"opens now: not yet", []*sfs.SFSObject{seasonTowerUnopened(70111, 0, evTestNow)}, false},
		{"opens later", []*sfs.SFSObject{seasonTowerUnopened(70111, 0, evTestNow.Add(time.Minute))}, false},
		{"one of two open", []*sfs.SFSObject{seasonTowerUnopened(70111, 0, evTestNow.Add(time.Minute)),
			seasonTowerUnopened(70112, 0, evTestNow.Add(-time.Minute))}, true},
		{"no openTime", []*sfs.SFSObject{obj("stageId", int32(70111))}, true},
	} {
		if got := seasonTowerAnyStageOpen(c.stages, now); got != c.want {
			t.Errorf("%s: open %v, want %v", c.name, got, c.want)
		}
	}
	// One stage open is enough for the window: the open stage's reached floor is claimed.
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonTowerInfoCmd {
			return seasonTowerReply(0, "", seasonTowerStage(70111, 10, ""), seasonTowerUnopened(70112, 0, evTestNow.Add(time.Hour)))
		}
		return obj("stageId", p.GetInt("stageId"), "rewardList", "")
	})
	if err := runSeasonTowerRewards(conn, evInit(30)); err != nil {
		t.Fatal(err)
	}
	if got := fake.only(seasonTowerRewardCmd); len(got) != 1 || got[0].Params.GetInt("stageId") != 70111 {
		t.Errorf("claims %v, want one for stage 70111", fake.cmds())
	}
}

func TestSeasonTowerErrorStops(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonTowerRewardCmd {
			return evErr("E7")
		}
		return seasonTowerS7(cmd, p)
	})
	if err := runSeasonTowerRewards(conn, evInit(30)); err == nil || !strings.Contains(err.Error(), "E7") {
		t.Errorf("err = %v, want E7", err)
	}
	if n := len(fake.only(seasonTowerRewardCmd)); n != 1 {
		t.Errorf("sent %d claims, want 1: an error stops the claims", n)
	}
	// An errorCode on the tower info sends no claim and is the run's error.
	conn, fake = startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject { return evErr("E8") })
	if err := runSeasonTowerRewards(conn, evInit(30)); err == nil || !strings.Contains(err.Error(), "E8") {
		t.Errorf("info refused: err = %v, want E8", err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonTowerInfoCmd {
		t.Errorf("info refused: sent %q, want only the info", got)
	}
}

// TestSeasonTowerNeverSendsTheBox: a summary group with a highScoreReward and rewardState 0, the
// client's safe-box offer (Lua 845 LWSeasonTowerManager.lua:767-788, 949-955), sends nothing:
// season.tower.box.award is held (1.0.371 decision D8).
func TestSeasonTowerNeverSendsTheBox(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		o := seasonTowerReply(8000, "")
		o.PutInt("group", 7014)
		o.PutUtfString("highScoreReward", "1;2")
		o.PutInt("rewardState", 0)
		return o
	})
	if err := runSeasonTowerRewards(conn, evInit(30)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonTowerInfoCmd {
		t.Errorf("sent %q, want only the tower info", got)
	}
}

// TestSeasonTowerTablesMatchTheDump pins seasonTowerGroupScoreRewards, seasonTowerSummaryGroups,
// seasonTowerStageFloorRewards and the two steps against the dump in LASTWAR_TABLES: every
// season_tower_group row's score_reward and is_summary_group, and every season_tower_stage row's
// stage_reward (Lua 845 LWSeasonTowerGroupTemplate.lua:91-102, 140, 163-165;
// LWSeasonTowerStageTemplate.lua:36-77). Skipped without LASTWAR_TABLES.
func TestSeasonTowerTablesMatchTheDump(t *testing.T) {
	groups := eventTableDump(t, "season_tower_group")
	stages := eventTableDump(t, "season_tower_stage")
	check := func(table, id, col string, step int64, parts int, want map[int32]int, r map[string]any) {
		t.Helper()
		var items []string
		if s := eventDumpScalar(r[col]); s != "" {
			items = strings.Split(s, "|")
		}
		for i, item := range items {
			p := strings.Split(item, ";")
			if len(p) != parts || p[0] != strconv.FormatInt(int64(i+1)*step, 10) {
				t.Errorf("%s %s %s item %d = %q, want %d parts, the first %d", table, id, col, i+1, item, parts, int64(i+1)*step)
			}
		}
		n, err := strconv.Atoi(id)
		if err != nil {
			t.Fatalf("%s id %q: %v", table, id, err)
		}
		if got, ok := want[int32(n)]; !ok || got != len(items) {
			t.Errorf("%s %s has %d %s items; the Go table has %d (present %v)", table, id, len(items), col, got, ok)
		}
	}
	summaries := 0
	for id, r := range groups {
		check("season_tower_group", id, "score_reward", seasonTowerScoreStep, 3, seasonTowerGroupScoreRewards, r)
		n, _ := strconv.Atoi(id)
		summary := eventDumpScalar(r["is_summary_group"]) == "1"
		if summary {
			summaries++
		}
		if seasonTowerSummaryGroups[int32(n)] != summary {
			t.Errorf("season_tower_group %s is_summary_group %q; seasonTowerSummaryGroups has it: %v", id,
				eventDumpScalar(r["is_summary_group"]), seasonTowerSummaryGroups[int32(n)])
		}
	}
	if summaries != len(seasonTowerSummaryGroups) {
		t.Errorf("the dump has %d summary groups; seasonTowerSummaryGroups has %d", summaries, len(seasonTowerSummaryGroups))
	}
	for id, r := range stages {
		check("season_tower_stage", id, "stage_reward", seasonTowerFloorStep, 2, seasonTowerStageFloorRewards, r)
	}
	if len(groups) != len(seasonTowerGroupScoreRewards) || len(stages) != len(seasonTowerStageFloorRewards) {
		t.Errorf("the dump has %d groups and %d stages; the Go tables %d and %d", len(groups), len(stages),
			len(seasonTowerGroupScoreRewards), len(seasonTowerStageFloorRewards))
	}
}
