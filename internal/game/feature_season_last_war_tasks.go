package game

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"lastwar-client/internal/session"
	"lastwar-client/internal/sfs"
)

// Season Last War ("Eve of the decisive battle") task rewards (1.0.371 audit D8: SEASON-LUA-V3),
// OPT-IN, claims only. Static-only, from Lua 845 (1.0.371) and tables 40863, not sent live yet;
// every Lua citation in this file is Lua 845.
//
// In season the client asks at login for lw.season.activity.eve.decisive.battle.info {needReward:
// Bool true} when the source server's subdivision type is Mummy, MummyV2, Darkness, NineNation or
// NineNationRainforest (SeasonDataManager.lua:178-217; GetLastWarActivityInfoMessage.lua:4-7); the
// panel of a SeasonLastWar entry (type 250, EnumType.lua:6349) asks again
// (Season3LastWarItem.lua:159). Only two panels send the claim: Season3LastWar, shown in the Mummy
// seasons (Season_4_0 and Season_4_1, SeasonActivityManager.lua:172-175, 388-390), and
// Season4LastWar, shown in Darkness (Season_5_0, :182-185); the NineNation hubs show none. The
// reply's tasks[{id, state, num, reward}] is the task list (GetLastWarActivityInfoMessage.lua:9-21;
// the id at Season4LastWarItem.lua:153-161). A task in TaskState.CanReceive (1,
// EnumType.lua:5296-5302) lights the red dot (RedPoint/Node/Season/S4/SeasonLastWar.lua:12-24) and
// a panel's box sends lw.season.activity.eve.decisive.battle.task {activityId: Int, taskId:
// UtfString} with its table task id (Season3LastWarItem.lua:57-70; Season4LastWarItem.lua:36-49;
// GetLastWarActivityRewardMessage.lua:4-8). The task's progress comes from the player's own
// fights; this feature never fights, it only claims.
//
// Which task each panel claims, mirrored exactly (seasonLastWarDue):
//   - Season3LastWar (Mummy seasons) has one task box, for the first activity_task row of the
//     activity's task_type (Season3LastWarItem.lua:145-158; ActivityTaskTemplateManager.lua:45-66).
//     It reads only the reply's tasks[1] (GetLastWarActivityInfoMessage.lua:16-19;
//     Season3LastWarItem.lua:171-204), never its id, and sends the table id when tasks[1] is
//     CanReceive (:57-63): at most one claim.
//   - Season4LastWar (Darkness) has a task box for each of the row's para_1 and para_4
//     activity_task rows (Season4LastWar.lua:104-107; Season4LastWarItem.lua:124-138), each paired
//     with the reply task whose toInt(id) is that row's id (:153-162); a box sends its id when that
//     task is CanReceive.
//
// Table activity's task_type and para columns are not generated, so seasonLastWarMummyTask and
// seasonLastWarDarknessTasks hand-copy them; an open activity missing from its panel's table is
// skipped with a Warn before anything is sent. No error code is registered as benign: every reply
// is logged at Info and an errorCode stops the claims.
const (
	seasonLastWarFeature   = "season-last-war-tasks"
	seasonLastWarActType   = 250 // EnumActivity.SeasonLastWar
	seasonLastWarInfoCmd   = "lw.season.activity.eve.decisive.battle.info"
	seasonLastWarRewardCmd = "lw.season.activity.eve.decisive.battle.task"
	seasonLastWarDarkness  = 5 // SeasonMapType Darkness (Season_5_0): the Season4LastWar panel
)

// seasonLastWarMummyTypes are the subdivision types whose hub shows the Season3LastWar panel: Mummy
// 4 (Season_4_0) and MummyV2 40001 (Season_4_1). With Darkness 5 (Season_5_0, the Season4LastWar
// panel) they are the claim's only senders (SeasonMapType, EnumType.lua:3888-3899;
// SeasonActivityManager.lua:172-175, 182-185, 388-390). The login's info also goes out in
// NineNation 6 and NineNationRainforest 60001 (SeasonDataManager.lua:203-217), but no panel there
// claims, so neither does this feature.
var seasonLastWarMummyTypes = []int32{4, 40001}

// seasonLastWarMummyTask is table activity (tables 40863) for the Season3LastWar panel: a type-250
// row of a Mummy season -> the first activity_task row of its task_type, the panel's only task
// (TestSeasonLastWarTasksMatchTheDump pins it).
var seasonLastWarMummyTask = map[int32]int64{
	1000086: 100908001, // Season 3, task_type 808
	1000087: 100908001, // Season 3, task_type 808
	1201026: 100808001, // Season 7, task_type 819
}

// seasonLastWarDarknessTasks is table activity (tables 40863) for the Season4LastWar panel: a
// type-250 row of the Darkness season -> its para_1 and para_4 activity_task rows, in that order
// (TestSeasonLastWarTasksMatchTheDump pins it).
var seasonLastWarDarknessTasks = map[int32][]int64{
	1200022: {100810001, 100810002}, // Season 4
}

func init() {
	registerFeature(Feature{
		Name:    seasonLastWarFeature,
		Summary: "OPT-IN: in season, claim the Season Last War (eve of the decisive battle) task rewards once complete (static-only, not validated live)",
		Run:     runSeasonLastWarTasks,
	})
}

// seasonSubdivisionType is SeasonUtil.TypeAndType1ToSubdivisionType of a config row: its type, or
// type * 10000 + type1 when type1 is set (SeasonUtil.lua:409-414; SeasonInfoTemplate.lua:228-239).
func seasonSubdivisionType(r seasonConfigRow) int32 {
	if r.type1 == 0 {
		return r.typ
	}
	return r.typ*10000 + r.type1
}

func runSeasonLastWarTasks(conn *session.GameConn, in *Init) error {
	if in == nil || in.Raw == nil {
		return nil
	}
	s := Activities(conn, in)
	acts := s.Open(seasonLastWarActType) // the window and needMainCityLevel (12 on 1201026)
	if len(acts) == 0 {
		return nil
	}
	a := acts[0]
	season := evSeasonID(in)
	if season <= 0 {
		slog.Info(seasonLastWarFeature+": a Season Last War activity is listed, but the account is not in season; nothing sent", "activity", a.ID)
		return nil
	}
	cfg, cfgID, ok := evSeasonConfig(in)
	if !ok {
		slog.Warn(seasonLastWarFeature+": init playerServerSeasonInfo.seasonConfigId is missing or not in table lw_season; skipping",
			"season", season, "seasonConfigId", cfgID, "tableVersion", tableVersion)
		return nil
	}
	sub := seasonSubdivisionType(cfg)
	mummy := slices.Contains(seasonLastWarMummyTypes, sub)
	var ids []int64
	var known bool
	switch {
	case mummy:
		var id int64
		id, known = seasonLastWarMummyTask[a.ID]
		ids = []int64{id}
	case sub == seasonLastWarDarkness:
		ids, known = seasonLastWarDarknessTasks[a.ID]
	default:
		slog.Info(seasonLastWarFeature+": the client asks for no Last War tasks in this season type",
			"season", season, "seasonConfigId", cfgID, "subdivisionType", sub)
		return nil
	}
	if !known {
		slog.Warn(seasonLastWarFeature+": the activity is not in this season type's hand-copied Last War task table; nothing sent",
			"activity", a.ID, "season", season, "subdivisionType", sub, "tableVersion", tableVersion)
		return nil
	}
	p := sfs.NewSFSObject()
	p.PutBool("needReward", true)
	// The info carries no activity id: one read covers every open entry.
	info, err := s.Info(seasonLastWarFeature+" task info", seasonLastWarInfoCmd, a, p)
	if err != nil {
		return err
	}
	tasks := evObjects(info, "tasks")
	var firstID string
	if len(tasks) > 0 {
		firstID = evString(tasks[0], "id")
	}
	due := seasonLastWarDue(mummy, ids, tasks)
	slog.Info(seasonLastWarFeature+": task info", "activity", a.ID, "season", season, "openEntries", len(acts),
		"keys", info.Keys(), "tasks", len(tasks), "firstTaskId", firstID, "tableTasks", ids, "due", due)
	b := &evBatch{conn: conn}
	for _, id := range due {
		c := evActivityIDParam(a)
		c.PutUtfString("taskId", strconv.FormatInt(id, 10)) // tostring(taskId), GetLastWarActivityRewardMessage.lua:7
		if !evTaskSend(b, fmt.Sprintf("%s: task %d (activity %d)", seasonLastWarFeature, id, a.ID), seasonLastWarRewardCmd, c) {
			break // a command not validated live: an error stops the claims
		}
	}
	if len(due) > 0 {
		s.Forget(seasonLastWarInfoCmd, a)
	}
	return b.err()
}

// seasonLastWarDue lists the table task ids the panel would claim. The Season3LastWar panel (mummy)
// claims its one table id when the reply's first task is CanReceive, whatever that task's id
// (Season3LastWarItem.lua:57-63, 171-204). The Season4LastWar panel claims each of its table ids
// whose reply task, matched by toInt(id), is CanReceive (Season4LastWarItem.lua:36-49, 153-191).
func seasonLastWarDue(mummy bool, ids []int64, tasks []*sfs.SFSObject) []int64 {
	claimable := func(t *sfs.SFSObject) bool {
		st, ok := evNum(t, "state")
		return ok && st == eventTaskStateClaimable
	}
	if mummy {
		if len(tasks) > 0 && claimable(tasks[0]) {
			return ids[:1]
		}
		return nil
	}
	var due []int64
	for _, id := range ids {
		for _, t := range tasks {
			if tid, ok := evNum(t, "id"); ok && tid == id {
				if claimable(t) {
					due = append(due, id)
				}
				break // the client takes the first task with that id
			}
		}
	}
	return due
}
