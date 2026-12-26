package tools

import "fmt"

// entryDisables is what an unfit program costs when one entry names it: that
// entry's start and nothing else on the host.
const entryDisables = "starting this entry; it stays listed, marked unstartable"

// EntryProgram is the finding for a program one entry names in place of its
// backend's own (docs/specs/TOOLS.md, A program an entry names). file is the entry
// file that names it, and runnable what Runnable answered for it — asked by the
// caller, so one that draws can hand over an answer it already has.
//
// It judges presence alone, which is all that is known of such a program until a
// start asks it for its build (CheckEntryProgram).
func EntryProgram(program, file string, runnable error) Tool {
	tool := Tool{Name: Name(program)}
	if runnable != nil {
		tool.Status = StatusMissing
		tool.Disables = withCause(entryDisables, runnable.Error())
		tool.Fix = fmt.Sprintf("correct `program` in %s", file)
		return tool
	}
	tool.Path = program
	return tool
}

// CheckEntryProgram is that finding as a start needs it: the program is there,
// and one that serves in place of llama-server is a build that shares the hub
// cache. It runs the program to learn the second, so it belongs to a start and
// never to a read of the tree. serves is the program the entry's backend runs.
func CheckEntryProgram(serves Name, program, file string) Tool {
	return checkEntryProgram(serves, program, file, runProbe)
}

func checkEntryProgram(serves Name, program, file string, version probeRunner) Tool {
	tool := EntryProgram(program, file, Runnable(program))
	if !tool.Usable() || serves != LlamaServer {
		return tool
	}
	return judgeBuild(tool, buildReader{
		called:   program,
		disables: entryDisables,
		again:    "start it again",
	}, version)
}
