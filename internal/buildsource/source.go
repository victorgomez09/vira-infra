package buildsource

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

func Validate(revision, branch, dir string) error {
	if revision != "" && !commitHash.MatchString(revision) {
		return errors.New("revision must be a full lowercase commit hash")
	}
	if branch != "" {
		if revision != "" {
			return errors.New("branch and revision cannot be combined")
		}
		if len(branch) > 255 || strings.HasPrefix(branch, "-") || strings.HasSuffix(branch, ".") ||
			strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
			strings.ContainsAny(branch, " ~^:?*[\\\x7f") {
			return errors.New("invalid branch name")
		}
		for _, part := range strings.Split(branch, "/") {
			if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
				return errors.New("invalid branch name")
			}
			for _, r := range part {
				if r < 32 {
					return errors.New("invalid branch name")
				}
			}
		}
	}
	if dir == "" || dir == "." {
		return nil
	}
	if len(dir) > 1024 || path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\\\x00") {
		return errors.New("build path must be a relative directory inside the repository")
	}
	for _, part := range strings.Split(dir, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return errors.New("build path must be a relative directory inside the repository")
		}
	}
	return nil
}
