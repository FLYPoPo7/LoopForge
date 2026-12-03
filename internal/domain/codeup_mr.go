package domain

import (
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Codeup identities occupy the existing delivery project field without posing
// as GitLab or changing repository/Git transport identities.
const MRProjectCodeup = "codeup:"

func CodeupMRProject(project string) (host, path string, ok bool) {
	if !strings.HasPrefix(project, MRProjectCodeup) {
		return "", "", false
	}
	host, path, ok = strings.Cut(strings.TrimPrefix(project, MRProjectCodeup), "/")
	endpoint, err := ParseGitHTTPEndpoint("https://" + host)
	if !ok || err != nil || endpoint.Authority != host || path == "" {
		return "", "", false
	}
	for _, part := range strings.Split(path, "/") {
		if !externalPathPart.MatchString(part) || part == "." || part == ".." {
			return "", "", false
		}
	}
	return host, path, true
}

func parseCodeupMRURL(raw string) (project string, iid int, link string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || (parts[len(parts)-2] != "change" && parts[len(parts)-2] != "merge_request") {
		return
	}
	iid, err = strconv.Atoi(parts[len(parts)-1])
	if err != nil || iid <= 0 {
		return "", 0, "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	project = MRProjectCodeup + host + "/" + strings.Join(parts[:len(parts)-2], "/")
	if _, _, valid := CodeupMRProject(project); !valid {
		return "", 0, "", false
	}
	// Preserve the actual API-returned URL, including its supported web route.
	return project, iid, strings.TrimSpace(raw), true
}

// CodeupMRVerification is control-plane evidence, never an Agent decision or
// report. It lives in the existing node payload (no new table/column) so a
// restart cannot turn manual approval or artifact URLs into remote success.
// Entries include unchanged repositories; Passed is set only for a full gate.
type CodeupMRVerification struct {
	CheckedAt         time.Time                  `json:"checkedAt"`
	ResponsibleUserID int64                      `json:"responsibleUserId"`
	Attempt           int                        `json:"attempt"`
	Passed            bool                       `json:"passed"`
	Repositories      []CodeupVerifiedRepository `json:"repositories"`
}

type CodeupVerifiedRepository struct {
	RepositoryID string     `json:"repositoryId"`
	Project      string     `json:"project"`
	SourceBranch string     `json:"sourceBranch"`
	TargetBranch string     `json:"targetBranch"`
	LocalTip     string     `json:"localTip"`
	PushedTip    string     `json:"pushedTip"`
	Ahead        int        `json:"ahead"`
	MR           DeliveryMR `json:"mr"`
}

// SameCodeupDeliveryExecution binds observations and registration to the same
// execution. Terminal settlement may change Run.Status or telemetry revisions;
// repository/executor ownership and node attempts/evidence must stay identical.
func SameCodeupDeliveryExecution(expected, current Run) bool {
	a, b := expected.ExecutionContext, current.ExecutionContext
	if expected.ID != current.ID || expected.Generation != current.Generation || a.IssueID != b.IssueID || a.ProjectID != b.ProjectID || a.ResponsibleUserID != b.ResponsibleUserID || a.ExecutionMode != b.ExecutionMode || a.ExecutionRunnerID != b.ExecutionRunnerID || a.RunnerWorkspaceLayout != b.RunnerWorkspaceLayout || a.WorkspaceRunID != b.WorkspaceRunID || a.ParentRunID != b.ParentRunID || expected.WorkspaceHost != current.WorkspaceHost || expected.WorkspaceRoot != current.WorkspaceRoot || !reflect.DeepEqual(expected.RepositoryContexts(), current.RepositoryContexts()) || len(expected.Nodes) != len(current.Nodes) {
		return false
	}
	for id, before := range expected.Nodes {
		after := current.Nodes[id]
		if before == nil || after == nil {
			if before != nil || after != nil {
				return false
			}
			continue
		}
		if before.Status != after.Status || before.Attempt != after.Attempt || !before.StartedAt.Equal(after.StartedAt) || !before.FinishedAt.Equal(after.FinishedAt) || !reflect.DeepEqual(before.CodeupMRVerification, after.CodeupMRVerification) {
			return false
		}
	}
	return true
}
