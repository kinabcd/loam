package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"
)

var startTime = time.Now()
var outDir = "out"
var binName = "loam"
var sourcePath = "./cmd/loam"

var tasks map[string]Task = map[string]Task{
	"generate": {[]string{}, commandFunc("go", "generate", "./...")},
	"build": {[]string{"generate"}, sequences(
		build("linux", "amd64", sourcePath),
		build("linux", "arm64", sourcePath),
		build("windows", "amd64", sourcePath),
	)},
	"buildcurrent": {[]string{"generate"}, build("", "", sourcePath)},
	"update": {[]string{}, sequences(
		commandFunc("go", "get", "-u"),
		commandFunc("go", "mod", "tidy"),
	)},
	"test": {[]string{"generate"}, commandFunc("go", "test")},
}

var completedTasks []string = []string{}

type Task struct {
	Dependency []string
	Runnable   func() error
}

func main() {
	var err error = nil
	if len(os.Args) > 1 {
		err = runTask(os.Args[1])
	} else {
		err = runTask("build")
	}
	if err != nil {
		fmt.Println()
		fmt.Println(err)
	}
}

func runTask(name string) (err error) {
	if slices.Contains(completedTasks, name) {
		return nil
	}
	task, ok := tasks[name]
	if !ok {
		return errors.New("task " + name + " not existed")
	}
	for _, dependency := range task.Dependency {
		if err = runTask(dependency); err != nil {
			return err
		}
	}
	fmt.Printf("Start task %s\n", name)

	if task.Runnable != nil {
		if err = task.Runnable(); err != nil {
			return fmt.Errorf("task %s failed: %w", name, err)
		}
	}
	fmt.Println()
	completedTasks = append(completedTasks, name)
	return nil
}

func outName(goos, goarch string) string {
	outName := binName
	if goos != "" {
		outName += "-" + goos
	}
	if goarch != "" {
		outName += "-" + goarch
	}
	if goos == "windows" {
		outName += ".exe"
	}
	return outName
}
func build(goos, goarch string, sourcePath string) func() error {
	return func() error {
		buildtag := "preview"
		if _, err := os.Stat(".BUILD_TAG"); !errors.Is(err, os.ErrNotExist) {
			bytes, _ := os.ReadFile(".BUILD_TAG")
			buildtag = strings.ReplaceAll(string(bytes), "\n", "")
			buildtag = strings.ReplaceAll(buildtag, "\r", "")
		}
		buildtime := startTime.Format("2006-01-02 15:04:05")
		outBin := path.Join(outDir, outName(goos, goarch))
		ldflags := fmt.Sprintf(
			"--ldflags=-s -w -X 'main.goversion=%s' -X 'main.buildtime=%s' -X 'main.buildtag=%s'",
			runtime.Version(), buildtime, buildtag,
		)
		cmd := command("go", "build", "-o", outBin, ldflags, "-trimpath", sourcePath)
		if goos != "" {
			cmd.Env = replaceEnv(cmd.Env, "GOOS", goos)
		}
		if goarch != "" {
			cmd.Env = replaceEnv(cmd.Env, "GOARCH", goarch)
		}
		if goos != "windows" {
			cmd.Env = replaceEnv(cmd.Env, "CGO_ENABLED", "0")
		}
		fmt.Printf("🔨 Building: %s, buildtag=%s, buildtime=%s\n", outBin, buildtag, buildtime)
		return cmd.Run()
	}
}

func commandFunc(name string, args ...string) func() error {
	return func() error { return command(name, args...).Run() }
}
func command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(cmd.Env, os.Environ()...)
	return cmd
}
func replaceEnv(env []string, key, value string) (newEnv []string) {
	newEnv = slices.DeleteFunc(env, func(item string) bool { return strings.HasPrefix(item, key+"=") })
	newEnv = append(newEnv, key+"="+value)
	return
}
func sequences(runnables ...(func() error)) func() error {
	return func() (err error) {
		for _, runnable := range runnables {
			if err = runnable(); err != nil {
				return
			}
		}
		return
	}
}
func ignoreError(runnable func() error) func() error {
	return func() error {
		runnable()
		return nil
	}
}
