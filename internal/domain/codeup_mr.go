package domain

import (
	"net/url"
	"strconv"
	"strings"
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
