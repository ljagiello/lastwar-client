package game

import (
	"strconv"
	"strings"
	"testing"

	"lastwar-client/internal/sfs"
)

// seasonLastWarActivity is table activity's Season 7 Last War row (tables 40863: type 250,
// needMainCityLevel 12, task_type 819).
const seasonLastWarActivity = 1201026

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
	return evWithSeason(evInit(hq, evActivity(seasonLastWarActivity)), season)
}

func TestSeasonLastWarRowIsTheSeasonLastWar(t *testing.T) {
	if r, ok := activityRowOf(seasonLastWarActivity); !ok || r.typ != seasonLastWarActType || r.needHQ != 12 {
		t.Errorf("activity %d = %+v, %v; want a type-%d row needing HQ 12", seasonLastWarActivity, r, ok, seasonLastWarActType)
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
	noID := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return obj("tasks", []*sfs.SFSObject{obj("state", 1)})
	}
	noTasks := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject { return sfs.NewSFSObject() }
	for name, c := range map[string]struct {
		in    *Init
		reply func(string, *sfs.SFSObject) *sfs.SFSObject
		want  string
	}{
		"out of season":             {evInit(30, evActivity(seasonLastWarActivity)), seasonLastWarS7, ""},
		"no Last War activity":      {evWithSeason(evInit(30), 7), seasonLastWarS7, ""},
		"HQ below 12":               {seasonLastWarInit(7, 11), seasonLastWarS7, ""},
		"Desert season":             {seasonLastWarInit(1, 30), seasonLastWarS7, ""},
		"Snow season":               {seasonLastWarInit(2, 30), seasonLastWarS7, ""},
		"NineNation (no panel)":     {seasonLastWarInit(5, 30), seasonLastWarS7, ""},
		"Rainforest (no panel)":     {seasonLastWarInit(6, 30), seasonLastWarS7, ""},
		"nothing claimable":         {seasonLastWarInit(7, 30), noneDue, seasonLastWarInfoCmd},
		"claimable task without id": {seasonLastWarInit(7, 30), noID, seasonLastWarInfoCmd},
		"reply without tasks":       {seasonLastWarInit(7, 30), noTasks, seasonLastWarInfoCmd},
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
	// The other seasons with a Last War panel: S3 Mummy (Season3LastWar), S4 Darkness (Season4LastWar).
	for _, season := range []int32{3, 4} {
		conn, fake := startEvFake(t, seasonLastWarS7)
		if err := runSeasonLastWarTasks(conn, seasonLastWarInit(season, 30)); err != nil {
			t.Fatal(err)
		}
		if n := len(fake.only(seasonLastWarRewardCmd)); n != 1 {
			t.Errorf("S%d: sent %d claims, want 1", season, n)
		}
	}
}

func TestSeasonLastWarErrorStops(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonLastWarRewardCmd {
			return evErr("E7")
		}
		return seasonLastWarReply([2]int32{100808001, 1}, [2]int32{100808002, 1})
	})
	if err := runSeasonLastWarTasks(conn, seasonLastWarInit(7, 30)); err == nil || !strings.Contains(err.Error(), "E7") {
		t.Errorf("err = %v, want E7", err)
	}
	if n := len(fake.only(seasonLastWarRewardCmd)); n != 1 {
		t.Errorf("sent %d claims, want 1: an error stops the claims", n)
	}
}

// TestSeasonLastWarTaskTypeHasOneTask pins the taskId deviation against the dump in LASTWAR_TABLES.
// The Season3LastWar panel, shown in the Mummy seasons (Season_4_0 and Season_4_1, Lua 845
// SeasonActivityManager.lua:172-175, 388-390), claims the first activity_task row of the activity's
// task_type (Season3LastWarItem.lua:145-153); this feature claims the reply task's id. With exactly
// one row per task_type both name the same task. The Season4LastWar panel (Season_5_0, :182-185)
// already pairs its para_1 and para_4 task rows with the reply by id (Season4LastWarItem.lua:131,
// 153-161), so those must be activity_task rows. Skipped without LASTWAR_TABLES.
func TestSeasonLastWarTaskTypeHasOneTask(t *testing.T) {
	acts := eventTableDump(t, "activity")
	tasks := eventTableDump(t, "activity_task")
	byType := map[string][]string{}
	for id, r := range tasks {
		if tt := eventDumpScalar(r["task_type"]); tt != "" {
			byType[tt] = append(byType[tt], id)
		}
	}
	seen := false
	for id, r := range acts {
		if eventDumpScalar(r["type"]) != strconv.Itoa(seasonLastWarActType) {
			continue
		}
		tt := eventDumpScalar(r["task_type"])
		switch cond := eventDumpScalar(r["season_condition"]); cond {
		case "3-3", "7-7": // the Mummy seasons' Season3LastWar panel
			if n := len(byType[tt]); n != 1 {
				t.Errorf("activity %s (type 250, season %s) task_type %q has %d activity_task rows %v, want exactly 1", id, cond, tt, n, byType[tt])
			}
			if id == strconv.Itoa(seasonLastWarActivity) {
				seen = true
			}
		case "4-4": // the Season4LastWar panel: para_1 and para_4 are the task rows
			for _, col := range []string{"para_1", "para_4"} {
				if task := eventDumpScalar(r[col]); tasks[task] == nil {
					t.Errorf("activity %s (type 250, season 4) %s %q is not an activity_task row", id, col, task)
				}
			}
		default:
			t.Errorf("activity %s (type 250) season_condition %q: no Last War panel traced for it", id, cond)
		}
	}
	if !seen {
		t.Errorf("the dump has no Season 7 type-250 row %d", seasonLastWarActivity)
	}
}
