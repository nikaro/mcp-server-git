package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type textOut struct {
	Output string `json:"output"`
}

type statusIn struct {
	Path string `json:"path"`
}

func gitStatus(ctx context.Context, req *mcp.CallToolRequest, in statusIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	out, err := runGit(ctx, root, "status")
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type logIn struct {
	Path     string `json:"path"`
	MaxCount int    `json:"maxCount,omitempty"`
	Revision string `json:"revision,omitempty"`
	Oneline  bool   `json:"oneline,omitempty"`
}

func gitLog(ctx context.Context, req *mcp.CallToolRequest, in logIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	if in.Revision != "" {
		if err := rejectFlag("revision", in.Revision); err != nil {
			return nil, textOut{}, err
		}
	}
	args := []string{"log", "--date=short", "--pretty=format:%h %ad %an <%ae> %s"}
	if in.MaxCount > 0 {
		args = append(args, "-n", strconv.Itoa(in.MaxCount))
	} else {
		args = append(args, "-n", "50")
	}
	if in.Revision != "" {
		args = append(args, in.Revision)
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type diffIn struct {
	Path             string   `json:"path"`
	Target           string   `json:"target,omitempty"` // commit/branch to compare against working tree, or range endpoint
	Source           string   `json:"source,omitempty"` // with target: diff source..target
	Paths            []string `json:"paths,omitempty"`  // limit to these repo-relative files
	Staged           bool     `json:"staged,omitempty"`
	IncludeUntracked bool     `json:"includeUntracked,omitempty"`
	NameOnly         bool     `json:"nameOnly,omitempty"`
	Stat             bool     `json:"stat,omitempty"`
	ContextLines     int      `json:"contextLines,omitempty"`
}

func gitDiff(ctx context.Context, req *mcp.CallToolRequest, in diffIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("target", []string{in.Target, in.Source}); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("path", in.Paths); err != nil {
		return nil, textOut{}, err
	}
	// The rev argument: a range when both source and target are given, else
	// the single target. Validate it resolves so a typo errors instead of
	// producing an empty diff.
	rev := ""
	switch {
	case in.Source != "" && in.Target != "":
		rev = in.Source + ".." + in.Target
	case in.Target != "":
		rev = in.Target
	case in.Source != "":
		rev = in.Source
	}
	if rev != "" {
		if err := validateDiffTarget(ctx, root, rev); err != nil {
			return nil, textOut{}, err
		}
	}
	u := in.ContextLines
	if u <= 0 {
		u = 3
	}
	args := []string{"diff", fmt.Sprintf("--unified=%d", u)}
	if in.Staged {
		args = append(args, "--cached")
	}
	if in.NameOnly {
		args = append(args, "--name-only")
	}
	if in.Stat {
		args = append(args, "--stat")
	}
	if rev != "" {
		args = append(args, rev)
	}
	if len(in.Paths) > 0 {
		args = append(args, "--")
		args = append(args, in.Paths...)
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	if in.IncludeUntracked && !in.Staged {
		untracked, _ := runGit(ctx, root, "ls-files", "--others", "--exclude-standard")
		for _, f := range strings.Split(strings.TrimSpace(untracked), "\n") {
			if f == "" {
				continue
			}
			// --no-index exits 1 when files differ, which is the point.
			d, _, _ := runGitFull(ctx, root, "diff", "--no-index", "--", "/dev/null", f)
			out += d
		}
	}
	return nil, textOut{Output: out}, nil
}

// validateDiffTarget accepts a single revision or a range of two, mirroring
// the official server: the whole string first, then each range endpoint.
func validateDiffTarget(ctx context.Context, root, target string) error {
	if _, err := runGit(ctx, root, "rev-parse", "--verify", "--quiet", target+"^{commit}"); err == nil {
		return nil
	}
	start := strings.Index(target, "..")
	if start == -1 || target == ".." || target == "..." {
		return fmt.Errorf("invalid target %q: not a revision or range", target)
	}
	end := start + 3
	if strings.HasPrefix(target[start:], "...") {
		// already 3
	} else {
		end = start + 2
	}
	for _, ep := range []string{target[:start], target[end:]} {
		if strings.HasPrefix(ep, "-") {
			return fmt.Errorf("invalid target %q: range endpoint %q must not start with '-'", target, ep)
		}
		rev := ep
		if rev == "" {
			rev = "HEAD"
		}
		if _, err := runGit(ctx, root, "rev-parse", "--verify", "--quiet", rev+"^{commit}"); err != nil {
			return fmt.Errorf("invalid target %q: %q does not resolve to a commit", target, ep)
		}
	}
	return nil
}

type showIn struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
	StatOnly bool   `json:"statOnly,omitempty"`
}

func gitShow(ctx context.Context, req *mcp.CallToolRequest, in showIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	if in.Revision == "" {
		in.Revision = "HEAD"
	}
	if err := rejectFlag("revision", in.Revision); err != nil {
		return nil, textOut{}, err
	}
	args := []string{"show", "--date=short", "--pretty=format:%h %ad %an <%ae> %s"}
	if in.StatOnly {
		args = append(args, "--stat")
	}
	args = append(args, in.Revision)
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type blameLine struct {
	Line       int    `json:"line"`
	Commit     string `json:"commit"`
	Author     string `json:"author"`
	AuthorTime int64  `json:"authorTime"`
	Summary    string `json:"summary,omitempty"`
	Content    string `json:"content"`
}

type blameOut struct {
	File  string      `json:"file"`
	Lines []blameLine `json:"lines"`
}

type blameIn struct {
	Path             string `json:"path"`
	File             string `json:"file"`
	StartLine        int    `json:"startLine,omitempty"`
	EndLine          int    `json:"endLine,omitempty"`
	IgnoreWhitespace bool   `json:"ignoreWhitespace,omitempty"`
}

func gitBlame(ctx context.Context, req *mcp.CallToolRequest, in blameIn) (*mcp.CallToolResult, blameOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, blameOut{}, err
	}
	if err := rejectFlag("file", in.File); err != nil {
		return nil, blameOut{}, err
	}
	args := []string{"blame", "--porcelain"}
	if in.IgnoreWhitespace {
		args = append(args, "-w")
	}
	if in.StartLine > 0 {
		if in.EndLine > 0 {
			args = append(args, fmt.Sprintf("-L%d,%d", in.StartLine, in.EndLine))
		} else {
			args = append(args, fmt.Sprintf("-L%d,", in.StartLine))
		}
	}
	args = append(args, "--", in.File)
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, blameOut{}, err
	}
	return nil, blameOut{File: in.File, Lines: parseBlamePorcelain(out)}, nil
}

// parseBlamePorcelain turns `git blame --porcelain` into per-line records.
// A 40-hex line opens a record; header fields follow; the content is the
// tab-prefixed line. Header fields repeat only when the commit changes.
func parseBlamePorcelain(out string) []blameLine {
	var lines []blameLine
	var cur *blameLine
	for _, raw := range strings.Split(out, "\n") {
		if raw == "" {
			continue
		}
		if len(raw) >= 40 && isHex(raw[:40]) && strings.HasPrefix(raw[40:], " ") {
			parts := strings.SplitN(raw, " ", 4)
			ln, _ := strconv.Atoi(parts[2])
			lines = append(lines, blameLine{Line: ln, Commit: parts[0]})
			cur = &lines[len(lines)-1]
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(raw, "author "):
			cur.Author = strings.TrimPrefix(raw, "author ")
		case strings.HasPrefix(raw, "author-time "):
			cur.AuthorTime, _ = strconv.ParseInt(strings.TrimPrefix(raw, "author-time "), 10, 64)
		case strings.HasPrefix(raw, "summary "):
			cur.Summary = strings.TrimPrefix(raw, "summary ")
		case strings.HasPrefix(raw, "\t"):
			cur.Content = strings.TrimPrefix(raw, "\t")
		}
	}
	return lines
}

func isHex(s string) bool {
	for _, c := range s {
		if ('0' > c || c > '9') && ('a' > c || c > 'f') && ('A' > c || c > 'F') {
			return false
		}
	}
	return true
}

type remoteIn struct {
	Path    string `json:"path"`
	Mode    string `json:"mode,omitempty"` // list (default) | add | remove | rename | get-url | set-url
	Name    string `json:"name,omitempty"`
	NewName string `json:"newName,omitempty"`
	URL     string `json:"url,omitempty"`
}

func gitRemote(ctx context.Context, req *mcp.CallToolRequest, in remoteIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = "list"
	}
	if err := rejectWriteMode(mode, "list", "get-url"); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("name", []string{in.Name, in.NewName}); err != nil {
		return nil, textOut{}, err
	}
	list := func() (*mcp.CallToolResult, textOut, error) {
		out, err := runGit(ctx, root, "remote", "-v")
		return nil, textOut{Output: out}, err
	}
	switch mode {
	case "list":
		return list()
	case "add":
		if in.Name == "" || in.URL == "" {
			return nil, textOut{}, fmt.Errorf("name and url are required for mode=add")
		}
		if _, err := runGit(ctx, root, "remote", "add", in.Name, in.URL); err != nil {
			return nil, textOut{}, err
		}
		return list()
	case "remove":
		if _, err := runGit(ctx, root, "remote", "remove", in.Name); err != nil {
			return nil, textOut{}, err
		}
		return list()
	case "rename":
		if in.NewName == "" {
			return nil, textOut{}, fmt.Errorf("newName is required for mode=rename")
		}
		if _, err := runGit(ctx, root, "remote", "rename", in.Name, in.NewName); err != nil {
			return nil, textOut{}, err
		}
		return list()
	case "get-url":
		out, err := runGit(ctx, root, "remote", "get-url", in.Name)
		return nil, textOut{Output: out}, err
	case "set-url":
		if in.URL == "" {
			return nil, textOut{}, fmt.Errorf("url is required for mode=set-url")
		}
		if _, err := runGit(ctx, root, "remote", "set-url", in.Name, in.URL); err != nil {
			return nil, textOut{}, err
		}
		return list()
	default:
		return nil, textOut{}, fmt.Errorf("unknown mode %q (want list|add|remove|rename|get-url|set-url)", mode)
	}
}

type reflogIn struct {
	Path     string `json:"path"`
	MaxCount int    `json:"maxCount,omitempty"`
}

func gitReflog(ctx context.Context, req *mcp.CallToolRequest, in reflogIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	n := in.MaxCount
	if n <= 0 {
		n = 20
	}
	out, err := runGit(ctx, root, "reflog", "show", "HEAD", "--date=short", fmt.Sprintf("--pretty=format:%%h %%ad %%gs"), "-n", strconv.Itoa(n))
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}
