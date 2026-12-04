package game

import (
	"fmt"
	"log/slog"

	"lastwar-client/internal/session"
)

// Season photo tasks (1.0.371 audit D8: SL-6, SEA-10), OPT-IN, claims only. Static-only, from Lua
// 845 (1.0.371) and tables 40863, not sent live yet; every Lua citation in this file is Lua 845.
//
// A SeasonPhoto entry (type 253, EnumType.lua:6350) that passes CheckIsSend goes to
// SeasonPhotoManager:InitData, which keeps the entry's own id (ActivityListDataManager.lua:547-551;
// SeasonPhotoManager.lua:46-49). While the activity is active, that is open (startTime <= now <
// endTime) and the account in season or in a truce (SeasonPhotoManager.lua:63-65;
// SeasonUtil.lua:1446-1471), Init sends view.season.photo.taskList {activityId: Int}
// (SeasonPhotoManager.lua:27-33; ViewSeasonPhotoTasklistMessage.lua:4-7). The reply's
// photoTaskArr[{taskId, state, reward}] is the task list (:9-24). A task in TaskState.CanReceive
// (1, EnumType.lua:5296-5302) shows the claim button and a red dot (SeasonPhotoTaskCell.lua:90-111;
// SeasonPhotoTaskGroup.lua:15-28), and the button sends season.photo.task.get.reward
// {activityId: Int, taskId: Int} (SeasonPhotoTaskCell.lua:132-137;
// SeasonPhotoTaskGetRewardMessage.lua:4-8). In tables 40863 the Season 7 row 1201029 reads
// season_alliance_photo 30002, whose tasks are 30001 and 30002.
//
// Never sent: the claim-all form, taskId -1 (SeasonPhotoRewardView.lua:119-123); this feature
// claims task by task. The truce branch is not modelled (no truce reader exists here), so in a
// truce nothing is sent. No error code is registered as benign: every reply is logged at Info and
// an errorCode stops the claims.
const (
	seasonPhotoFeature     = "season-photo-tasks"
	seasonPhotoActType     = 253 // EnumActivity.SeasonPhoto
	seasonPhotoTaskListCmd = "view.season.photo.taskList"
	seasonPhotoTaskGetCmd  = "season.photo.task.get.reward"
)

func init() {
	registerFeature(Feature{
		Name:    seasonPhotoFeature,
		Summary: "OPT-IN: in season, claim the season photo activity's completed tasks one by one (static-only, not validated live)",
		Run:     runSeasonPhotoTasks,
	})
}

var seasonPhotoTaskList = evIntInfo("season photo task list response", seasonPhotoTaskListCmd, "activityId")

func runSeasonPhotoTasks(conn *session.GameConn, in *Init) error {
	if in == nil || in.Raw == nil {
		return nil
	}
	s := Activities(conn, in)
	acts := s.Open(seasonPhotoActType)
	if len(acts) == 0 {
		return nil
	}
	season := evSeasonID(in)
	if season <= 0 {
		slog.Info(seasonPhotoFeature+": a season photo activity is listed, but the account is not in season (a truce is not modelled); nothing sent",
			"activities", len(acts))
		return nil
	}
	now := evNow().UnixMilli()
	b := &evBatch{conn: conn}
	for _, a := range acts {
		if b.dead {
			break
		}
		if !seasonActivityOpenAt(a, now) {
			continue
		}
		info, err := seasonPhotoTaskList(s, a)
		if err != nil {
			b.add(err)
			continue
		}
		tasks := evObjects(info, "photoTaskArr")
		var due []int64
		for _, t := range tasks {
			if st, ok := evNum(t, "state"); !ok || st != eventTaskStateClaimable {
				continue
			}
			id, ok := evNum(t, "taskId")
			if !ok {
				slog.Warn(seasonPhotoFeature+": a claimable task has no taskId; skipping it", "activity", a.ID, "keys", t.Keys())
				continue
			}
			due = append(due, id)
		}
		slog.Info(seasonPhotoFeature+": task list", "activity", a.ID, "season", season, "keys", info.Keys(),
			"tasks", len(tasks), "due", due)
		for _, id := range due {
			p := evActivityIDParam(a)
			p.PutInt("taskId", int32(id))
			if !evTaskSend(b, fmt.Sprintf("%s: task %d (activity %d)", seasonPhotoFeature, id, a.ID), seasonPhotoTaskGetCmd, p) {
				return b.err() // a command not validated live: an error stops the claims
			}
		}
		if len(due) > 0 {
			s.Forget(seasonPhotoTaskListCmd, a)
		}
	}
	return b.err()
}

// seasonActivityOpenAt is the window half of SeasonUtil.IsSeasonActivityOpen: startTime <= now <
// endTime, with no tolerance (Lua 845 SeasonUtil.lua:1454-1460), on top of the sweep's CheckIsSend.
// The season half is each feature's own.
func seasonActivityOpenAt(a Activity, now int64) bool {
	return now >= a.StartTime() && now < a.EndTime()
}
