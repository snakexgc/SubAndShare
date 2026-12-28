package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"subandshare/internal/panel"
)

type panelUpdateInfo struct {
	Channel         string `json:"channel"`
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
}

var (
	releaseTag = regexp.MustCompile(`^v?[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)
	devTag     = regexp.MustCompile(`^dev\+[0-9a-fA-F]{7,40}$`)
	updateID   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

func validPanelTarget(channel, target string) bool {
	return channel == "stable" && releaseTag.MatchString(target) ||
		channel == "dev" && devTag.MatchString(target)
}

func readPanelUpdate(ctx context.Context, p *panel.Client, current string) (panelUpdateInfo, error) {
	var info panelUpdateInfo
	if err := p.Do(ctx, "GET", "/server/getPanelUpdateInfo", nil, &info); err != nil {
		return info, err
	}
	if !validPanelTarget(info.Channel, info.LatestVersion) || info.CurrentVersion == "" {
		return info, errors.New("面板返回的升级通道或版本信息无效")
	}
	// On the stable channel a dev build reports its base release here,
	// while /status identifies the running build by commit.
	if !(info.Channel == "stable" && devTag.MatchString(current)) && !sameVersion(current, info.CurrentVersion) {
		return info, errors.New("面板上报的当前版本不一致，请稍后重新检查")
	}
	return info, nil
}

func readXrayVersions(ctx context.Context, p *panel.Client) ([]string, error) {
	var tags []string
	if err := p.Do(ctx, "GET", "/server/getXrayVersion", nil, &tags); err != nil {
		return nil, err
	}
	// Preserve the panel's release order and exact path segment for installation.
	versions := []string{}
	seen := make(map[string]bool)
	for _, tag := range tags {
		key := strings.TrimPrefix(tag, "v")
		if releaseTag.MatchString(tag) && !seen[key] {
			versions = append(versions, tag)
			seen[key] = true
		}
	}
	return versions, nil
}

type versionChange struct{ ID, Current, Target, Channel string }

type versionRequest struct {
	versionChange
	Component, RunID string
}

func (s *server) applyMachineVersionBatch(ctx context.Context, c config, b []byte) (any, error) {
	var req struct {
		Component string
		Items     []versionChange
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || len(req.Items) < 1 || len(req.Items) > 4 ||
		(req.Component != "panel" && req.Component != "xray") {
		return nil, errors.New("请选择 1 至 4 台服务器及有效的升级组件")
	}

	// Reject malformed groups before dispatching any of their writes.
	seen := make(map[string]bool)
	for _, item := range req.Items {
		if item.ID == "" || item.ID != strings.TrimSpace(item.ID) || seen[item.ID] || strings.TrimSpace(item.Current) == "" {
			return nil, errors.New("服务器重复或缺少版本信息")
		}
		seen[item.ID] = true
		if req.Component == "panel" {
			if !validPanelTarget(item.Channel, item.Target) {
				return nil, errors.New("面板更新通道或目标版本无效")
			}
		} else if item.Channel != "" || !releaseTag.MatchString(item.Target) || !sameVersion(item.Target, req.Items[0].Target) {
			return nil, errors.New("批量切换 Xray-core 需要选择同一个有效版本")
		}
	}

	// The API holds the write lock for this bounded group. Independent panels
	// can run in parallel, with status checks left to subsequent read requests.
	results := make([]jsonObj, len(req.Items))
	var wg sync.WaitGroup
	for i, item := range req.Items {
		wg.Go(func() {
			v := versionRequest{versionChange: item, Component: req.Component}
			result, err := s.machineVersion(ctx, c, "machineVersionBatchApply", v)
			if err != nil {
				result = jsonObj{"accepted": false, "error": err.Error()}
				var uncertain *panel.UnconfirmedVersionWrite
				if errors.As(err, &uncertain) {
					result["unconfirmed"] = true
				}
			}
			result["id"] = item.ID
			results[i] = result
		})
	}
	wg.Wait()
	return jsonObj{"items": results}, nil
}

func (s *server) manageMachineVersions(ctx context.Context, c config, action string, b []byte) (any, error) {
	var req versionRequest
	if json.Unmarshal(b, &req) != nil || (req.RunID != "" && !updateID.MatchString(req.RunID)) {
		return nil, errors.New("版本请求无效")
	}
	return s.machineVersion(ctx, c, action, req)
}

func (s *server) machineVersion(ctx context.Context, c config, action string, req versionRequest) (jsonObj, error) {
	p, st, err := s.panelStatus(ctx, c, req.ID)
	if err != nil {
		return nil, err
	}
	result := jsonObj{"version": st.Version, "xrayVersion": st.Xray.Version, "xray": st.Xray.State}
	if action == "machineVersionStatus" {
		if req.RunID != "" {
			// The status file can still describe the previous update during a
			// restart. Keep nanosecond run IDs as strings across the browser.
			var job struct {
				RunID, State string
				ExitCode     int
			}
			if err := p.Do(ctx, "GET", "/server/getUpdateStatus", nil, &job); err != nil {
				return nil, err
			}
			result["updateState"] = "pending"
			if job.RunID == req.RunID && (job.State == "success" || job.State == "failed") {
				result["updateState"], result["exitCode"] = job.State, job.ExitCode
			}
		}
		return result, nil
	}

	// Re-read the chosen component on submit under the normal write lock.
	// No browser-supplied URL, arbitrary tag or implicit channel change.
	apply := action == "machineVersionApply" || action == "machineVersionBatchApply"
	stale := errors.New("当前版本或可用版本已变化，请重新检查后确认")
	switch req.Component {
	case "panel":
		info, err := readPanelUpdate(ctx, p, st.Version)
		if err != nil {
			return nil, err
		}
		if !apply {
			result["panel"] = info
			return result, nil
		}
		if req.Current == "" || req.Current != st.Version || !info.UpdateAvailable ||
			req.Channel != info.Channel || req.Target != info.LatestVersion || sameVersion(req.Current, req.Target) {
			return nil, stale
		}
		// Pin this invocation to the confirmed channel without changing settings.
		form := url.Values{"dev": {strconv.FormatBool(info.Channel == "dev")}}
		var job struct{ RunID string }
		if err := p.Do(ctx, "POST", "/server/updatePanel", form, &job); err != nil {
			return nil, err
		}
		if !updateID.MatchString(job.RunID) {
			return nil, &panel.UnconfirmedVersionWrite{Err: errors.New("面板未返回有效的升级任务编号，请稍后核对实际版本")}
		}
		return jsonObj{"accepted": true, "runId": job.RunID}, nil
	case "xray":
		versions, err := readXrayVersions(ctx, p)
		if err != nil {
			return nil, err
		}
		if !apply {
			result["xrayVersions"] = versions
			return result, nil
		}
		// Different panels can list the common release with or without "v".
		// Use only the exact tag from this panel to build the request path.
		index := slices.IndexFunc(versions, func(tag string) bool {
			return tag == req.Target || action == "machineVersionBatchApply" && sameVersion(tag, req.Target)
		})
		if index < 0 || req.Current == "" || req.Current != st.Xray.Version || sameVersion(req.Current, req.Target) {
			return nil, stale
		}
		if err := p.Do(ctx, "POST", "/server/installXray/"+versions[index], nil, nil); err != nil {
			return nil, err
		}
		return jsonObj{"accepted": true}, nil
	default:
		return nil, errors.New("请选择 3x-ui 面板或 Xray-core")
	}
}
