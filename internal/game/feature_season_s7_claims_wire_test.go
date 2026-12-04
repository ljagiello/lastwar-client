package game

import (
	"testing"

	"lastwar-client/internal/sfs"
)

// TestSeasonPhotoTasksWire pins season-photo-tasks' wire shape as literals from Lua 845 (1.0.371):
//
//   - view.season.photo.taskList (MsgDefines.lua:2207): PutInt activityId
//     (ViewSeasonPhotoTasklistMessage.lua:4-7), sent by SeasonPhotoManager.lua:27-33.
//   - season.photo.task.get.reward (MsgDefines.lua:2208): PutInt activityId, PutInt taskId
//     (SeasonPhotoTaskGetRewardMessage.lua:4-8), sent per CanReceive task by
//     SeasonPhotoTaskCell.lua:132-137.
func TestSeasonPhotoTasksWire(t *testing.T) {
	withEvNow(t, evTestNow)
	got := bWireRun(t, "season-photo-tasks", seasonPhotoInit(), func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		switch cmd {
		case "view.season.photo.taskList":
			return seasonPhotoTaskReply([2]int32{30001, 1}, [2]int32{30002, 1}, [2]int32{30003, 2})
		case "season.photo.task.get.reward":
			return obj("photoTaskInfo", obj("taskId", p.GetInt("taskId"), "state", 2))
		}
		return evErr("unexpected command")
	})
	bWireCheck(t, got, []bWireReq{
		bReq("view.season.photo.taskList", bInt("activityId", 1201029)),
		bReq("season.photo.task.get.reward", bInt("activityId", 1201029), bInt("taskId", 30001)),
		bReq("season.photo.task.get.reward", bInt("activityId", 1201029), bInt("taskId", 30002)),
	})
}

// TestSeasonGreenRewardsWire pins season-green-rewards' wire shape as literals from Lua 845:
//
//   - season.green.city.activity.progress.info (MsgDefines.lua:2186): no params
//     (SeasonGreenCityProgressInfoMessage.lua:4-6), sent by SeasonGreenManager.lua:21-27.
//   - season.green.city.activity.progress.get.reward (MsgDefines.lua:2187): PutInt index
//     (SeasonGreenCityProgressGetRewardMessage.lua:4-7), sent by GreenRewardItem.lua:83-87.
func TestSeasonGreenRewardsWire(t *testing.T) {
	withEvNow(t, evTestNow)
	got := bWireRun(t, "season-green-rewards", seasonGreenInit(7), func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		switch cmd {
		case "season.green.city.activity.progress.info":
			return seasonGreenReply(20, []int32{1}, [2]int64{1, 5}, [2]int64{2, 10}, [2]int64{3, 20}, [2]int64{4, 40})
		case "season.green.city.activity.progress.get.reward":
			return obj("index", p.GetInt("index"))
		}
		return evErr("unexpected command")
	})
	bWireCheck(t, got, []bWireReq{
		bReq("season.green.city.activity.progress.info"),
		bReq("season.green.city.activity.progress.get.reward", bInt("index", 2)),
		bReq("season.green.city.activity.progress.get.reward", bInt("index", 3)),
	})
}

// TestSeasonLastWarTasksWire pins season-last-war-tasks' wire shape as literals from Lua 845:
//
//   - lw.season.activity.eve.decisive.battle.info (MsgDefines.lua:293): PutBool needReward true
//     (GetLastWarActivityInfoMessage.lua:4-7), sent by SeasonDataManager.lua:203-217.
//   - lw.season.activity.eve.decisive.battle.task (MsgDefines.lua:294): PutInt activityId,
//     PutUtfString taskId (GetLastWarActivityRewardMessage.lua:4-8), sent by
//     Season3LastWarItem.lua:57-70.
func TestSeasonLastWarTasksWire(t *testing.T) {
	withEvNow(t, evTestNow)
	got := bWireRun(t, "season-last-war-tasks", seasonLastWarInit(7, 30), func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		switch cmd {
		case "lw.season.activity.eve.decisive.battle.info":
			return seasonLastWarReply([2]int32{100808001, 1})
		case "lw.season.activity.eve.decisive.battle.task":
			return obj("reward", []*sfs.SFSObject{})
		}
		return evErr("unexpected command")
	})
	bWireCheck(t, got, []bWireReq{
		bReq("lw.season.activity.eve.decisive.battle.info", bWireParam{"needReward", sfs.SFSBool, true}),
		bReq("lw.season.activity.eve.decisive.battle.task", bInt("activityId", 1201026), bStr("taskId", "100808001")),
	})
}

// TestSeasonTowerRewardsWire pins season-tower-rewards' wire shape as literals from Lua 845:
//
//   - season.tower.info (MsgDefines.lua:3071): no params (SeasonTowerInfoMessage.lua:4-6), sent by
//     LWSeasonTowerManager.lua:87-89 on every init.
//   - season.tower.reward (MsgDefines.lua:3074): PutInt stageId, -1 for the group
//     (SeasonTowerRewardMessage.lua:4-7), sent by LWSeasonTowerManager.lua:517-519 from
//     LWUISeasonTowerRewardView.lua:123-130.
//
// Never season.tower.box.award (MsgDefines.lua:3092).
func TestSeasonTowerRewardsWire(t *testing.T) {
	withEvNow(t, evTestNow)
	got := bWireRun(t, "season-tower-rewards", evInit(30), func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		switch cmd {
		case "season.tower.info":
			return seasonTowerS7(cmd, p)
		case "season.tower.reward":
			return obj("stageId", p.GetInt("stageId"), "rewardList", "")
		}
		return evErr("unexpected command")
	})
	bWireCheck(t, got, []bWireReq{
		bReq("season.tower.info"),
		bReq("season.tower.reward", bInt("stageId", -1)),
		bReq("season.tower.reward", bInt("stageId", 70111)),
	})
}
