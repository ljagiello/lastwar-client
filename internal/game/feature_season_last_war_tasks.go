package game

import (
	"fmt"
	"log/slog"
	"slices"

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
// its box sends lw.season.activity.eve.decisive.battle.task {activityId: Int, taskId: UtfString}
// (Season3LastWarItem.lua:57-70; GetLastWarActivityRewardMessage.lua:4-8). The task's progress
// comes from the player's own fights; this feature never fights, it only claims.
//
// The taskId: the Season 7 panel sends the first activity_task row of the activity's task_type
// (Season3LastWarItem.lua:145-153; ActivityTaskTemplateManager.lua:45-65) and reads only tasks[1]'s
// state (:196-204). Table activity's task_type is not generated here, so this feature sends the
// reply task's own id, the pairing the Season 4 panel uses (Season4LastWarItem.lua:153-161). In
// tables 40863 row 1201026's task_type 819 has exactly one activity_task row, 100808001, so both
// readings name the same task (TestSeasonLastWarTaskTypeHasOneTask pins it). A claimable task
// without an id is skipped with a Warn. No error code is registered as benign: every reply is
// logged at Info and an errorCode stops the claims.
const (
	seasonLastWarFeature   = "season-last-war-tasks"
	seasonLastWarActType   = 250 // EnumActivity.SeasonLastWar
	seasonLastWarInfoCmd   = "lw.season.activity.eve.decisive.battle.info"
	seasonLastWarRewardCmd = "lw.season.activity.eve.decisive.battle.task"
)

// seasonLastWarMapTypes are the subdivision types whose hub shows a Last War panel, the claim's only
// senders: Mummy 4 (Season_4_0), MummyV2 40001 (Season_4_1) and Darkness 5 (Season_5_0)
// (SeasonMapType, EnumType.lua:3888-3899; SeasonActivityManager.lua:172-175, 182-185, 388-390).
// The login's info also goes out in NineNation 6 and NineNationRainforest 60001
// (SeasonDataManager.lua:203-217), but no panel there claims, so neither does this feature.
var seasonLastWarMapTypes = []int32{4, 40001, 5}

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
	if sub := seasonSubdivisionType(cfg); !slices.Contains(seasonLastWarMapTypes, sub) {
		slog.Info(seasonLastWarFeature+": the client asks for no Last War tasks in this season type",
			"season", season, "seasonConfigId", cfgID, "subdivisionType", sub)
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
	var due []string
	for _, t := range tasks {
		if st, ok := evNum(t, "state"); !ok || st != eventTaskStateClaimable {
			continue
		}
		id := evString(t, "id")
		if id == "" {
			slog.Warn(seasonLastWarFeature+": a claimable task has no id; skipping it", "activity", a.ID, "keys", t.Keys())
			continue
		}
		due = append(due, id)
	}
	slog.Info(seasonLastWarFeature+": task info", "activity", a.ID, "season", season, "openEntries", len(acts),
		"keys", info.Keys(), "tasks", len(tasks), "due", due)
	b := &evBatch{conn: conn}
	for _, id := range due {
		c := evActivityIDParam(a)
		c.PutUtfString("taskId", id)
		if !evTaskSend(b, fmt.Sprintf("%s: task %s (activity %d)", seasonLastWarFeature, id, a.ID), seasonLastWarRewardCmd, c) {
			break // a command not validated live: an error stops the claims
		}
	}
	if len(due) > 0 {
		s.Forget(seasonLastWarInfoCmd, a)
	}
	return b.err()
}
