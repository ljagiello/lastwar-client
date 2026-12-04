package game

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"lastwar-client/internal/sfs"
)

// seasonLastWarActivity is table activity's Season 7 Last War row (tables 40863: type 250,
// needMainCityLevel 12, task_type 819).
const seasonLastWarActivity = 1201026

// seasonLastWarDarknessActivity is the Season 4 (Darkness) Last War row (tables 40863: type 250,
// para_1 100810001, para_4 100810002).
const seasonLastWarDarknessActivity = 1200022

// seasonLastWarReply is a lw.season.activity.eve.decisive.battle.info reply whose tasks are {id,
// state} pairs (Lua 845 GetLastWarActivityInfoMessage.lua:9-21; Season4LastWarItem.lua:153-161).
func seasonLastWarReply(tasks ...[2]int32) *sfs.SFSObject {
	var list []*sfs.SFSObject
	for _, t := range tasks {
		list = append(list, obj("id", t[0], "state", t[1], "num", int32(100), "reward", []*sfs.SFSObject{}))
	}
	return obj("tasks", list)
}

// seasonLastWarS7 answers activity_task 100808001 (the only task_type-819 row of tables 40863) as
// claimable.
func seasonLastWarS7(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
	if cmd == seasonLastWarInfoCmd {
		return seasonLastWarReply([2]int32{100808001, 1})
	}
	return obj("reward", []*sfs.SFSObject{})
}

func seasonLastWarInit(season, hq int32) *Init {
	return seasonLastWarInitFor(seasonLastWarActivity, season, hq)
}

func seasonLastWarInitFor(activity, season, hq int32) *Init {
	return evWithSeason(evInit(hq, evActivity(activity)), season)
}

// seasonLastWarAnswer answers the info with reply and every claim with a reward.
func seasonLastWarAnswer(reply *sfs.SFSObject) func(string, *sfs.SFSObject) *sfs.SFSObject {
	return func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonLastWarInfoCmd {
			return reply
		}
		return obj("reward", []*sfs.SFSObject{})
	}
}

// seasonLastWarClaimed runs the feature and returns the claims' taskIds in order.
func seasonLastWarClaimed(t *testing.T, in *Init, reply func(string, *sfs.SFSObject) *sfs.SFSObject) []string {
	t.Helper()
	conn, fake := startEvFake(t, reply)
	if err := runSeasonLastWarTasks(conn, in); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range fake.only(seasonLastWarRewardCmd) {
		ids = append(ids, r.Params.GetString("taskId"))
	}
	return ids
}

func TestSeasonLastWarRowIsTheSeasonLastWar(t *testing.T) {
	ids := []int32{seasonLastWarActivity, seasonLastWarDarknessActivity}
	for id := range seasonLastWarMummyTask {
		ids = append(ids, id)
	}
	for id := range seasonLastWarDarknessTasks {
		ids = append(ids, id)
	}
	for _, id := range ids {
		if r, ok := activityRowOf(id); !ok || r.typ != seasonLastWarActType || r.needHQ != 12 {
			t.Errorf("activity %d = %+v, %v; want a type-%d row needing HQ 12", id, r, ok, seasonLastWarActType)
		}
	}
}

func TestSeasonLastWarClaimsCanReceiveTasks(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, seasonLastWarS7)
	if err := runSeasonLastWarTasks(conn, seasonLastWarInit(7, 30)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonLastWarInfoCmd+","+seasonLastWarRewardCmd {
		t.Fatalf("sent %q, want the task info and one claim", got)
	}
	reqs := fake.requests()
	seasonParamIs(t, reqs[0].Params, "needReward", sfs.SFSBool, true)
	seasonParamIs(t, reqs[1].Params, "activityId", sfs.SFSInt, int32(seasonLastWarActivity))
	seasonParamIs(t, reqs[1].Params, "taskId", sfs.SFSUtfString, "100808001")
}

// TestSeasonLastWarMummyReadsOnlyTheFirstTask: the Season3LastWar panel reads only the reply's
// tasks[1] and claims its own table task id when that task is CanReceive (Lua 845
// GetLastWarActivityInfoMessage.lua:16-19; Season3LastWarItem.lua:57-63, 145-158, 171-204).
func TestSeasonLastWarMummyReadsOnlyTheFirstTask(t *testing.T) {
	withEvNow(t, evTestNow)
	for _, c := range []struct {
		name   string
		season int32
		act    int32
		reply  *sfs.SFSObject
		want   []string
	}{
		{"first received, second claimable", 7, seasonLastWarActivity,
			seasonLastWarReply([2]int32{100808001, 2}, [2]int32{100808002, 1}), nil},
		{"first in progress, second claimable", 7, seasonLastWarActivity,
			seasonLastWarReply([2]int32{100808001, 0}, [2]int32{100808001, 1}), nil},
		{"two claimable: one claim", 7, seasonLastWarActivity,
			seasonLastWarReply([2]int32{100808001, 1}, [2]int32{100808002, 1}), []string{"100808001"}},
		{"first claimable under another id: the table id", 7, seasonLastWarActivity,
			seasonLastWarReply([2]int32{100808002, 1}), []string{"100808001"}},
		{"first claimable without an id: the table id", 7, seasonLastWarActivity,
			obj("tasks", []*sfs.SFSObject{obj("state", 1)}), []string{"100808001"}},
		{"Season 3 row", 3, 1000086, seasonLastWarReply([2]int32{100908001, 1}), []string{"100908001"}},
		{"Season 3 second row", 3, 1000087, seasonLastWarReply([2]int32{100908001, 1}), []string{"100908001"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := seasonLastWarClaimed(t, seasonLastWarInitFor(c.act, c.season, 30), seasonLastWarAnswer(c.reply))
			if !slices.Equal(got, c.want) {
				t.Errorf("claimed %v, want %v", got, c.want)
			}
		})
	}
}

// TestSeasonLastWarDarknessClaimsItsParaTasks: the Season4LastWar panel pairs its para_1 and para_4
// task rows with the reply's tasks by toInt(id) and claims each that is CanReceive (Lua 845
// Season4LastWar.lua:104-107; Season4LastWarItem.lua:36-49, 124-138, 153-191).
func TestSeasonLastWarDarknessClaimsItsParaTasks(t *testing.T) {
	withEvNow(t, evTestNow)
	stringID := obj("tasks", []*sfs.SFSObject{obj("id", "100810002", "state", 1)})
	for _, c := range []struct {
		name  string
		reply *sfs.SFSObject
		want  []string
	}{
		{"both claimable, in para order; others ignored",
			seasonLastWarReply([2]int32{999, 1}, [2]int32{100810002, 1}, [2]int32{100810001, 1}), []string{"100810001", "100810002"}},
		{"one claimable", seasonLastWarReply([2]int32{100810001, 2}, [2]int32{100810002, 1}), []string{"100810002"}},
		{"none claimable", seasonLastWarReply([2]int32{100810001, 2}, [2]int32{100810002, 0}), nil},
		{"only other tasks claimable", seasonLastWarReply([2]int32{100808001, 1}, [2]int32{100810003, 1}), nil},
		{"the first task with an id decides", seasonLastWarReply([2]int32{100810001, 2}, [2]int32{100810001, 1}), nil},
		{"id sent as a string", stringID, []string{"100810002"}},
		{"claimable task without id", obj("tasks", []*sfs.SFSObject{obj("state", 1)}), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := seasonLastWarClaimed(t, seasonLastWarInitFor(seasonLastWarDarknessActivity, 4, 30), seasonLastWarAnswer(c.reply))
			if !slices.Equal(got, c.want) {
				t.Errorf("claimed %v, want %v", got, c.want)
			}
		})
	}
}

func TestSeasonSubdivisionType(t *testing.T) {
	for season, want := range map[int32]int32{1: 1, 2: 3, 3: 4, 4: 5, 5: 6, 6: 60001, 7: 40001} {
		row := seasonConfigTable[evSeasonConfigIDs[season]]
		if got := seasonSubdivisionType(row); got != want {
			t.Errorf("S%d config %d: subdivision type %d, want %d", season, evSeasonConfigIDs[season], got, want)
		}
	}
}

func TestSeasonLastWarSkips(t *testing.T) {
	withEvNow(t, evTestNow)
	noneDue := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return seasonLastWarReply([2]int32{100808001, 2}, [2]int32{100808002, 0})
	}
	noTasks := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject { return sfs.NewSFSObject() }
	for name, c := range map[string]struct {
		in    *Init
		reply func(string, *sfs.SFSObject) *sfs.SFSObject
		want  string
	}{
		"out of season":         {evInit(30, evActivity(seasonLastWarActivity)), seasonLastWarS7, ""},
		"ended season":          {evSeasonEnded(seasonLastWarInit(7, 30)), seasonLastWarS7, ""}, // config 1477 still reads
		"no Last War activity":  {evWithSeason(evInit(30), 7), seasonLastWarS7, ""},
		"HQ below 12":           {seasonLastWarInit(7, 11), seasonLastWarS7, ""},
		"Desert season":         {seasonLastWarInit(1, 30), seasonLastWarS7, ""},
		"Snow season":           {seasonLastWarInit(2, 30), seasonLastWarS7, ""},
		"NineNation (no panel)": {seasonLastWarInit(5, 30), seasonLastWarS7, ""},
		"Rainforest (no panel)": {seasonLastWarInit(6, 30), seasonLastWarS7, ""},
		"Darkness row in a Mummy season": {seasonLastWarInitFor(seasonLastWarDarknessActivity, 7, 30),
			seasonLastWarS7, ""},
		"Mummy row in the Darkness season": {seasonLastWarInit(4, 30), seasonLastWarS7, ""},
		"nothing claimable":                {seasonLastWarInit(7, 30), noneDue, seasonLastWarInfoCmd},
		"reply without tasks":              {seasonLastWarInit(7, 30), noTasks, seasonLastWarInfoCmd},
	} {
		t.Run(name, func(t *testing.T) {
			conn, fake := startEvFake(t, c.reply)
			if err := runSeasonLastWarTasks(conn, c.in); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(fake.cmds(), ","); got != c.want {
				t.Errorf("sent %q, want %q", got, c.want)
			}
		})
	}
}

func TestSeasonLastWarErrorStops(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonLastWarRewardCmd {
			return evErr("E7")
		}
		return seasonLastWarReply([2]int32{100810001, 1}, [2]int32{100810002, 1})
	})
	if err := runSeasonLastWarTasks(conn, seasonLastWarInitFor(seasonLastWarDarknessActivity, 4, 30)); err == nil || !strings.Contains(err.Error(), "E7") {
		t.Errorf("err = %v, want E7", err)
	}
	if n := len(fake.only(seasonLastWarRewardCmd)); n != 1 {
		t.Errorf("sent %d claims, want 1: an error stops the claims", n)
	}
	// Season 7's one claim refused is the run's error.
	conn, fake = startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonLastWarRewardCmd {
			return evErr("E8")
		}
		return seasonLastWarS7(cmd, p)
	})
	if err := runSeasonLastWarTasks(conn, seasonLastWarInit(7, 30)); err == nil || !strings.Contains(err.Error(), "E8") {
		t.Errorf("S7: err = %v, want E8", err)
	}
	if n := len(fake.only(seasonLastWarRewardCmd)); n != 1 {
		t.Errorf("S7: sent %d claims, want 1", n)
	}
}

// TestSeasonLastWarTasksMatchTheDump pins seasonLastWarMummyTask and seasonLastWarDarknessTasks
// against the dump in LASTWAR_TABLES, both ways: every type-250 activity row is in the table of its
// season's panel and nothing else is.
//   - The Season3LastWar panel, shown in the Mummy seasons (Season_4_0 and Season_4_1, Lua 845
//     SeasonActivityManager.lua:172-175, 388-390), claims the first activity_task row of the row's
//     task_type (Season3LastWarItem.lua:145-158). The test requires exactly one row per task_type,
//     so "first" is that row, and requires para_4 (item1's data, Season3LastWar.lua:112) not to be
//     an lw_status row, so the panel has a task box (Season3LastWarItem.lua:135-147).
//   - The Season4LastWar panel (Season_5_0, :182-185) claims its para_1 and para_4 activity_task
//     rows (Season4LastWar.lua:104-107; Season4LastWarItem.lua:124-138).
//
// Skipped without LASTWAR_TABLES.
func TestSeasonLastWarTasksMatchTheDump(t *testing.T) {
	acts := eventTableDump(t, "activity")
	tasks := eventTableDump(t, "activity_task")
	status := eventTableDump(t, "lw_status")
	byType := map[string][]string{}
	for id, r := range tasks {
		if tt := eventDumpScalar(r["task_type"]); tt != "" {
			byType[tt] = append(byType[tt], id)
		}
	}
	mummy, darkness := map[int32]bool{}, map[int32]bool{}
	for key, r := range acts {
		if eventDumpScalar(r["type"]) != strconv.Itoa(seasonLastWarActType) {
			continue
		}
		n, err := strconv.Atoi(key)
		if err != nil {
			t.Fatalf("activity id %q: %v", key, err)
		}
		id := int32(n)
		tt := eventDumpScalar(r["task_type"])
		switch cond := eventDumpScalar(r["season_condition"]); cond {
		case "3-3", "7-7": // the Mummy seasons' Season3LastWar panel
			mummy[id] = true
			if n := len(byType[tt]); n != 1 {
				t.Errorf("activity %d (type 250, season %s) task_type %q has %d activity_task rows %v, want exactly 1", id, cond, tt, n, byType[tt])
				continue
			}
			if want, got := byType[tt][0], seasonLastWarMummyTask[id]; strconv.FormatInt(got, 10) != want {
				t.Errorf("seasonLastWarMummyTask[%d] = %d, want %s (task_type %s)", id, got, want, tt)
			}
			if p4 := eventDumpScalar(r["para_4"]); status[p4] != nil {
				t.Errorf("activity %d para_4 %q is an lw_status row: the Season3LastWar panel would have no task box", id, p4)
			}
		case "4-4": // the Season4LastWar panel: para_1 and para_4 are the task rows
			darkness[id] = true
			var want []int64
			for _, col := range []string{"para_1", "para_4"} {
				task := eventDumpScalar(r[col])
				if tasks[task] == nil {
					t.Errorf("activity %d (type 250, season 4) %s %q is not an activity_task row", id, col, task)
				}
				v, _ := strconv.ParseInt(task, 10, 64)
				want = append(want, v)
			}
			if got := seasonLastWarDarknessTasks[id]; !slices.Equal(got, want) {
				t.Errorf("seasonLastWarDarknessTasks[%d] = %v, want %v (para_1, para_4)", id, got, want)
			}
		default:
			t.Errorf("activity %d (type 250) season_condition %q: no Last War panel traced for it", id, cond)
		}
	}
	for id := range seasonLastWarMummyTask {
		if !mummy[id] {
			t.Errorf("seasonLastWarMummyTask has %d, which is no Mummy-season type-250 row in the dump", id)
		}
	}
	for id := range seasonLastWarDarknessTasks {
		if !darkness[id] {
			t.Errorf("seasonLastWarDarknessTasks has %d, which is no Darkness-season type-250 row in the dump", id)
		}
	}
	if !mummy[seasonLastWarActivity] {
		t.Errorf("the dump has no Season 7 type-250 row %d", seasonLastWarActivity)
	}
}
