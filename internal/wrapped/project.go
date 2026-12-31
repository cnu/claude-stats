package wrapped

import (
	"path"
	"strings"
)

const (
	tempProject    = "(temporary folders)"
	unknownProject = "(unknown)"
)

var tempRoots = []string{"/tmp/", "/private/tmp/", "/var/folders/", "/private/var/folders/", "/run/user/"}

// projectNames maps each project directory to a name that is the same on every
// machine. Worktrees get the name of their repository.
func projectNames(dirs map[string]bool) map[string]string {
	names := make(map[string]string, len(dirs))
	byBase := make(map[string]map[string]bool)
	repoOnly := make(map[string]string)

	for dir := range dirs {
		root, repo := resolveWorktree(dir, dirs)
		if repo != "" {
			repoOnly[dir] = repo
			continue
		}
		name := shortName(root)
		names[dir] = name
		base := path.Base(name)
		if byBase[base] == nil {
			byBase[base] = make(map[string]bool)
		}
		byBase[base][name] = true
	}

	// These worktrees are outside the repository, so only its base name is
	// known. Use the full name if exactly one project has that base name.
	for dir, repo := range repoOnly {
		names[dir] = repo
		if len(byBase[repo]) == 1 {
			for name := range byBase[repo] {
				names[dir] = name
			}
		}
	}
	return names
}

// resolveWorktree returns the repository directory of a worktree inside its
// repository (<repo>/.claude/worktrees/<name>), or the repository name of a
// worktree in a shared folder (~/.t3/worktrees/<repo>/<name>). Other
// directories are returned unchanged. The known directories help to tell
// <repo>/worktrees/<name>/<subfolder> from a shared folder.
func resolveWorktree(dir string, known map[string]bool) (root, repo string) {
	parts := strings.Split(path.Clean(dir), "/")
	for i, p := range parts {
		if i < 2 || i+1 >= len(parts) {
			continue
		}
		below := parts[i+1:]
		parent := parts[:i]
		shared := false
		switch p {
		case ".claude-worktrees":
			shared = true
		case ".worktrees":
			shared = isHome(parent)
		case "worktrees":
			switch owner := parts[i-1]; {
			case owner == ".claude":
				parent = parts[:i-1]
				shared = isHome(parent)
			case owner == ".codex":
				// The order is <id>/<repo>.
				if len(below) < 2 {
					return dir, ""
				}
				return "", below[1]
			case strings.HasPrefix(owner, "."):
				shared = true
			default:
				shared = isHome(parent) || (len(below) >= 2 && !known[strings.Join(parent, "/")])
			}
		default:
			continue
		}
		if !shared {
			return strings.Join(parent, "/"), ""
		}
		if len(below) < 2 {
			return dir, ""
		}
		return "", below[0]
	}
	return dir, ""
}

// isHome reports whether the path parts are a home directory.
func isHome(parts []string) bool {
	if len(parts) == 2 {
		return parts[0] == "" && parts[1] == "root"
	}
	return len(parts) == 3 && parts[0] == "" && (parts[1] == "home" || parts[1] == "Users")
}

// shortName returns the last two parts of a directory, with ~ for the home
// directory.
func shortName(dir string) string {
	if dir == "" {
		return unknownProject
	}
	dir = path.Clean(dir)
	for _, root := range tempRoots {
		if strings.HasPrefix(dir+"/", root) {
			return tempProject
		}
	}
	parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
	if len(parts) >= 2 && (parts[0] == "home" || parts[0] == "Users") {
		parts = append([]string{"~"}, parts[2:]...)
	}
	return strings.Join(parts[max(0, len(parts)-2):], "/")
}
