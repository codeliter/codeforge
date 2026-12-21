package review

import (
	"hash/fnv"
	"strconv"
	"strings"
)

// A follow-up round should only confirm fixes, yet a reviewer that finds nearly every bug also raises a different
// handful of edge cases on each run, and each one that blocks costs another round. So a follow-up finding is told apart
// by where it lies. One on code the fix touched blocks as any other. One on code the last round already read, which that
// round did not report, is late: it blocks when it repeats (another reviewer or the second run raised it too) or a test
// proves it, and is otherwise shown as a lead. It is never dropped.

// fixReach is how many lines around a changed line still count as the fix: a fix can break the code beside it.
const fixReach = 10

// maxAlign bounds the table that lines up two versions of a file; a larger rewrite counts as changed throughout.
const maxAlign = 4_000_000

// FileLines fingerprints the lines of the changed files, for the next round to tell what the fix touched. Secrets and
// unreadable files are left out, and a finding in a file that is not in it is never late.
func FileLines(repo string, files []string) map[string][]string {
	out := make(map[string][]string, len(files))
	for _, f := range files {
		if secretName.MatchString(f) {
			continue
		}
		if data, err := readInRepo(repo, f); err == nil {
			out[f] = lineHashes(string(data))
		}
	}
	return out
}

func lineHashes(text string) []string {
	lines := strings.Split(text, "\n")
	out := make([]string, len(lines))
	for i, l := range lines {
		h := fnv.New64a()
		h.Write([]byte(l))
		out[i] = strconv.FormatUint(h.Sum64(), 36)
	}
	return out
}

// Late reports whether f, raised in the round after r, is about code r already reviewed and did not report: its file
// was in r, no line within fixReach of it changed since, and no blocking finding of r was near it. now holds the lines
// of the files as they are.
func (r Round) Late(now map[string][]string, f Finding) bool {
	before, known := r.Lines[f.File]
	after, there := now[f.File]
	if !known || !there || f.Line < 1 || f.Line > len(after) {
		return false
	}
	old := alignLines(before, after)
	for i := max(f.Line-1-fixReach, 0); i <= min(f.Line-1+fixReach, len(after)-1); i++ {
		// A line with no counterpart is new; a jump between two counterparts is a deletion.
		if old[i] < 0 || i > 0 && old[i] != old[i-1]+1 {
			return false
		}
	}
	was := old[f.Line-1] + 1
	for _, b := range r.Blocking {
		if b.File == f.File && abs(b.Line-was) <= fixReach {
			return false // the earlier finding, still there
		}
	}
	return true
}

// alignLines gives, for each line of after, the index of the same line in before, or -1 when it is new.
func alignLines(before, after []string) []int {
	old := make([]int, len(after))
	for i := range old {
		old[i] = -1
	}
	head := 0
	for head < len(before) && head < len(after) && before[head] == after[head] {
		old[head] = head
		head++
	}
	b, a := len(before), len(after)
	for b > head && a > head && before[b-1] == after[a-1] {
		b--
		a--
		old[a] = b
	}
	rows, cols := b-head, a-head
	if rows == 0 || cols == 0 || rows*cols > maxAlign {
		return old
	}
	// common[i][j] is the longest common subsequence of before[head+i:b] and after[head+j:a].
	common := make([][]int32, rows+1)
	for i := range common {
		common[i] = make([]int32, cols+1)
	}
	for i := rows - 1; i >= 0; i-- {
		for j := cols - 1; j >= 0; j-- {
			if before[head+i] == after[head+j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	for i, j := 0, 0; i < rows && j < cols; {
		switch {
		case before[head+i] == after[head+j]:
			old[head+j] = head + i
			i++
			j++
		case common[i+1][j] >= common[i][j+1]:
			i++
		default:
			j++
		}
	}
	return old
}
