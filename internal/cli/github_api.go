package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// GitHub::API (utils/github/api.rb) and the parts of utils/github.rb the
// bump commands use.

const ghAPIURL = "https://api.github.com"

type ghAPIError struct {
	Status  int
	Message string
}

func (e *ghAPIError) Error() string { return "GitHub API Error: " + e.Message }

func ghNotFound(err error) bool {
	e, ok := err.(*ghAPIError)
	return ok && e.Status == 404
}

// ghCredentialsType is GitHub::API.credentials_type.
func ghCredentialsType() string {
	if os.Getenv("HOMEBREW_GITHUB_API_TOKEN") != "" {
		return "env_token"
	}
	if homebrew.GitHubToken() != "" {
		return "github_cli_token"
	}
	return "none"
}

func ghDo(method, u string, body any) ([]byte, http.Header, error) {
	if os.Getenv("HOMEBREW_NO_GITHUB_API") != "" {
		return nil, nil, &ghAPIError{0, "`$HOMEBREW_NO_GITHUB_API` is set"}
	}
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", homebrewCurlUA())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if t := homebrew.GitHubToken(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second}).Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		msg, _ := m["message"].(string)
		if msg == "" {
			msg = strings.TrimSpace(string(b))
		}
		if resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			msg = "Rate limit exceeded: " + msg
		}
		return b, resp.Header, &ghAPIError{resp.StatusCode, msg}
	}
	return b, resp.Header, nil
}

// ghOpenREST is GitHub::API.open_rest: GET, or POST when data is given.
func ghOpenREST(u string, data any) (any, error) {
	method := "GET"
	if data != nil {
		method = "POST"
	}
	b, _, err := ghDo(method, u, data)
	if err != nil {
		return nil, err
	}
	var v any
	if len(bytes.TrimSpace(b)) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("Failed to parse JSON response\n%v", err)
	}
	return v, nil
}

func ghOpenRESTMap(u string, data any) (map[string]any, error) {
	v, err := ghOpenREST(u, data)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

// ghPaginateREST is GitHub::API.paginate_rest.
func ghPaginateREST(u string, fn func([]any)) error {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		v, err := ghOpenREST(fmt.Sprintf("%s%sper_page=100&page=%d", u, sep, page), nil)
		if err != nil {
			return err
		}
		l, _ := v.([]any)
		fn(l)
		if len(l) < 100 {
			return nil
		}
	}
}

// ghGraphQL is GitHub::API.open_graphql.
func ghGraphQL(query string, vars map[string]any) (map[string]any, error) {
	body := map[string]any{"query": query}
	if vars != nil {
		body["variables"] = vars
	}
	m, err := ghOpenRESTMap(ghAPIURL+"/graphql", body)
	if err != nil {
		return nil, err
	}
	if errs, ok := m["errors"].([]any); ok && len(errs) > 0 {
		var msgs []string
		for _, e := range errs {
			if em, ok := e.(map[string]any); ok {
				msgs = append(msgs, fmt.Sprint(em["message"]))
			}
		}
		return nil, &ghAPIError{200, strings.Join(msgs, "\n")}
	}
	d, _ := m["data"].(map[string]any)
	return d, nil
}

// ghPaginateGraphQL is GitHub::API.paginate_graphql: fn returns the pageInfo.
func ghPaginateGraphQL(query string, vars map[string]any, fn func(map[string]any) map[string]any) error {
	if vars == nil {
		vars = map[string]any{}
	}
	for {
		d, err := ghGraphQL(query, vars)
		if err != nil {
			return err
		}
		pi := fn(d)
		if pi == nil || pi["hasNextPage"] != true {
			return nil
		}
		vars["after"] = pi["endCursor"]
	}
}

// ghPullRequestTitleRe is GitHub.pull_request_title_regex.
func ghPullRequestTitleRe(name, version string) *regexp.Regexp {
	if version == "" {
		return regexp.MustCompile(`(?i)(?:^|\s)` + regexp.QuoteMeta(name) + `(?::|,|\s|$)`)
	}
	return regexp.MustCompile(`(?i)(?:^|\s)` + regexp.QuoteMeta(name) + `(?::|,|\s)(?:.*\s)?` + regexp.QuoteMeta(version) + `(?::|,|\s|$)`)
}

// ghFetchPullRequests is GitHub.fetch_pull_requests.
func ghFetchPullRequests(name, repo, state, version string) []map[string]any {
	if os.Getenv("HOMEBREW_NO_GITHUB_API") != "" {
		return nil
	}
	re := ghPullRequestTitleRe(name, version)
	query := strings.TrimSpace("is:pr " + name + " " + version)
	var out []map[string]any
	if ghCredentialsType() == "none" {
		q := []string{query, "repo:" + repo}
		if state != "" {
			q = append(q, "state:"+state)
		}
		q = append(q, "in:title")
		m, err := ghOpenRESTMap(ghAPIURL+"/search/issues?q="+url.QueryEscape(strings.Join(q, " "))+"&per_page=100", nil)
		if err != nil {
			ui.Opoo("%v", err)
			return nil
		}
		for _, it := range anyList(m["items"]) {
			pr, _ := it.(map[string]any)
			if strings.Contains(fmt.Sprint(pr["html_url"]), "/pull/") && re.MatchString(fmt.Sprint(pr["title"])) {
				out = append(out, pr)
			}
		}
		return out
	}
	query += " repo:" + repo + " in:title"
	if state != "" {
		query += " state:" + state
	}
	gq := `query($query: String!, $after: String) {
  search(query: $query, type: ISSUE, first: 100, after: $after) {
    nodes {
      ... on PullRequest {
        number
        title
        url
        state
      }
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}
`
	err := ghPaginateGraphQL(gq, map[string]any{"query": query}, func(d map[string]any) map[string]any {
		s, _ := d["search"].(map[string]any)
		for _, n := range anyList(s["nodes"]) {
			pr, _ := n.(map[string]any)
			if pr != nil && re.MatchString(fmt.Sprint(pr["title"])) {
				pr["html_url"] = pr["url"]
				delete(pr, "url")
				pr["state"] = strings.ToLower(fmt.Sprint(pr["state"]))
				out = append(out, pr)
			}
		}
		pi, _ := s["pageInfo"].(map[string]any)
		return pi
	})
	if err != nil {
		ui.Opoo("%v", err)
	}
	return out
}

// ghCheckDuplicatePullRequests is GitHub.check_for_duplicate_pull_requests.
func ghCheckDuplicatePullRequests(name, repo, file, state, version string, quiet, official, strict bool) {
	prs := ghFetchPullRequests(name, repo, state, version)
	var dups []map[string]any
	for _, pr := range prs {
		changed := false
		_ = ghPaginateREST(fmt.Sprintf("%s/repos/%s/pulls/%v/files", ghAPIURL, repo, pr["number"]), func(l []any) {
			for _, f := range l {
				if fm, _ := f.(map[string]any); fm != nil && fm["filename"] == file {
					changed = true
				}
			}
		})
		if changed {
			dups = append(dups, pr)
		}
	}
	if len(dups) == 0 {
		return
	}
	confidence := "might be"
	if version != "" {
		confidence = "are"
	}
	statePrefix := ""
	if state != "" {
		statePrefix = state + " "
	}
	var list []string
	for _, pr := range dups {
		list = append(list, fmt.Sprintf("%v %v", pr["title"], pr["html_url"]))
	}
	dupMsg := fmt.Sprintf("These %spull requests %s duplicates:\n%s\n", statePrefix, confidence, strings.Join(list, "\n"))
	errMsg := "Duplicate PRs must not be opened.\nManually open these PRs if you are sure that they are not duplicates (and tell us that in the PR).\n"
	switch {
	case strict || (version != "" && official):
		ui.Odie("%s\n%s", strings.TrimRight(dupMsg, "\n"), errMsg)
	case !official:
		ui.Opoo("%s", dupMsg)
	case quiet:
		ui.Opoo("%s", errMsg)
	default:
		ui.Opoo("%s\n%s", strings.TrimRight(dupMsg, "\n"), errMsg)
	}
}

// ghTooManyOpenPRs is GitHub.too_many_open_prs? (official taps only).
func ghTooManyOpenPRs(tap string) bool {
	if !homebrew.OfficialTap(tap) || os.Getenv("HOMEBREW_TEST_BOT_AUTOBUMP") != "" {
		return false
	}
	if os.Getenv("HOMEBREW_NO_GITHUB_API") != "" {
		ui.Odie("Cannot count PRs as `$HOMEBREW_NO_GITHUB_API` is set!")
	}
	q := `query($after: String) {
  viewer {
    login
    pullRequests(first: 100, states: OPEN, after: $after) {
      totalCount
      nodes {
        baseRepository {
          owner {
            login
          }
        }
      }
      pageInfo {
        hasNextPage
        endCursor
      }
    }
  }
}
`
	fmt.Println()
	count, result := 0, false
	done := false
	err := ghPaginateGraphQL(q, nil, func(d map[string]any) map[string]any {
		if done {
			return nil
		}
		v, _ := d["viewer"].(map[string]any)
		if strings.EqualFold(fmt.Sprint(v["login"]), "brewtestbot") {
			done = true
			return nil
		}
		prs, _ := v["pullRequests"].(map[string]any)
		if num(prs, "totalCount") < 15 {
			done = true
			return nil
		}
		for _, n := range anyList(prs["nodes"]) {
			nm, _ := n.(map[string]any)
			if strings.EqualFold(fmt.Sprint(vdig(nm, "baseRepository", "owner", "login")), "homebrew") {
				count++
			}
		}
		if count >= 15 {
			result, done = true, true
			return nil
		}
		pi, _ := prs["pageInfo"].(map[string]any)
		return pi
	})
	if err != nil {
		if strings.Contains(err.Error(), "Resource protected by organization SAML enforcement") ||
			strings.Contains(err.Error(), "your IP address is not permitted to access this resource") {
			return false
		}
		ui.Odie("%v", err)
	}
	return result
}

// tapRemoteRepository is Tap#remote_repository (HOMEBREW_TAP_REPOSITORY_REGEX).
func tapRemoteRepository(dir string) string {
	remote := strings.TrimSpace(gitOut(dir, "config", "--get", "remote.origin.url"))
	m := regexp.MustCompile(`\A.+[/:]([^/:]+/[^/:]+?)(?:\.git/*|/*)\z`).FindStringSubmatch(remote)
	if m == nil {
		return ""
	}
	return m[1]
}

func gitOut(dir string, args ...string) string {
	out, _ := gitCmd(dir, args...).Output()
	return string(out)
}
