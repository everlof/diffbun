//go:build ignore

// Run explicitly from the repository root with the RISC-V toolchain on PATH.
// The ordinary landing build only consumes the resulting public measurements.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	fw "review-lens/internal/firmware"
)

const (
	repo    = "cnlohr/ch32fun"
	target  = "CH32V003"
	app     = "examples/i2c_slave/"
	lib     = "ch32v003fun/"
	prefix  = "riscv-none-elf-"
	handler = "I2C1_EV_IRQHandler"
)

type build struct {
	Commit, Digest           string
	Flash, RAM, HandlerFrame int64
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func run(dir, tool string, args ...string) []byte {
	cmd := exec.Command(tool, args...)
	cmd.Dir, cmd.Stderr = dir, os.Stderr
	out, err := cmd.Output()
	check(err)
	return out
}

func number(text []byte, pattern string) int64 {
	m := regexp.MustCompile(pattern).FindAllSubmatch(text, -1)
	if len(m) != 1 {
		log.Fatalf("expected one match for %q", pattern)
	}
	n, err := strconv.ParseInt(string(m[0][1]), 10, 64)
	check(err)
	return n
}

func capture(commit string, sequence int64) (build, fw.Record) {
	if !regexp.MustCompile("^[0-9a-f]{40}$").MatchString(commit) {
		log.Fatal("invalid commit")
	}
	dir, err := os.MkdirTemp("", "diffbun-ch32fun-")
	check(err)
	defer os.RemoveAll(dir)
	// Both revisions use the same inputs and flags. Never invoke a project's
	// Makefile, flashing tool, or generated executable.
	for _, name := range []string{
		lib + "ch32v003fun.c", lib + "ch32v003fun.h", lib + "ch32v003fun.ld",
		app + "i2c_slave.c", app + "i2c_slave.h", app + "funconfig.h",
	} {
		data := run(".build/landing-sources/ch32fun", "git", "show", commit+":"+name)
		path := filepath.Join(dir, name)
		check(os.MkdirAll(filepath.Dir(path), 0700))
		check(os.WriteFile(path, data, 0600))
	}
	gcc := prefix + "gcc"
	run(dir, gcc, "-E", "-P", "-x", "c", "-DTARGET_MCU="+target, "-DMCU_PACKAGE=1",
		"-DTARGET_MCU_LD=0", lib+"ch32v003fun.ld", "-o", "firmware.ld")
	usage := run(dir, gcc, "-march=rv32ec_zicsr", "-mabi=ilp32e", "-fstack-usage",
		"-ffunction-sections", "-fdata-sections", "-D"+target, "-Os", "-gdwarf-4",
		"-fdebug-prefix-map="+dir+"=.", "-msmall-data-limit=8", "-fno-tree-loop-distribute-patterns",
		"-Ich32v003fun", "-Iexamples/i2c_slave", "-std=gnu11", "-nostdlib", "-T", "firmware.ld",
		"-Wl,--print-memory-usage,--gc-sections", lib+"ch32v003fun.c", app+"i2c_slave.c",
		"-lgcc", "-o", "firmware.elf")
	image, err := os.ReadFile(filepath.Join(dir, "firmware.elf"))
	check(err)
	stack, err := os.ReadFile(filepath.Join(dir, "firmware.elf-i2c_slave.su"))
	check(err)
	b := build{
		Commit: commit, Digest: fw.Digest(image),
		Flash:        number(usage, `FLASH:\s+(\d+) B\s+16 KB`),
		RAM:          number(usage, `RAM:\s+(\d+) B\s+2 KB`),
		HandlerFrame: number(stack, `:`+handler+`\t(\d+)\tstatic\b`),
	}
	// Pass the actual ELF and linker totals through the product's portable reader.
	summary := fw.Summary{Schema: fw.Schema, Build: fw.Build{
		Target: fw.Target{Repository: repo, Board: target, Component: "i2c_slave", Variant: "size", Config: "rv32ec_zicsr"},
		Time:   time.Now().UTC(), Commit: commit, Kind: "commit", Digest: b.Digest,
		Workflow: "Local cross-build", Artifact: "firmware.elf", Run: sequence, Attempt: 1,
		Toolchain: "GCC 15.2.0", Optimization: "-Os", Analyzer: fw.Reader, Adapter: "portable/1"},
		Regions:  []fw.Region{{Name: "FLASH", Space: "flash", Used: b.Flash}, {Name: "RAM", Space: "ram", Used: b.RAM}},
		Coverage: []string{"regions"}}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	meta, err := z.Create("firmware.json")
	check(err)
	check(json.NewEncoder(meta).Encode(summary))
	elf, err := z.Create("firmware.elf")
	check(err)
	_, err = elf.Write(image)
	check(err)
	check(z.Close())
	record, err := fw.Read(context.Background(), buf.Bytes(), fw.Options{Repository: repo})
	check(err)
	// Use the same GNU nm attribution on both revisions, including data
	// objects and the weak interrupt vector aliases at address zero.
	lines := run(dir, prefix+"nm", "-S", "-l", "firmware.elf")
	for i, s := range record.Symbols {
		m := regexp.MustCompile(`(?m)^\w+ \w+ [A-Za-z] ` + regexp.QuoteMeta(s.Name) + `\t(?:\./)?(examples/i2c_slave/i2c_slave\.[ch]|ch32v003fun/ch32v003fun\.c):(\d+)$`).FindSubmatch(lines)
		if m != nil {
			record.Symbols[i].Path = string(m[1])
			record.Symbols[i].Line, err = strconv.Atoi(string(m[2]))
			check(err)
		}
	}
	return b, record
}

func main() {
	if string(run(".", prefix+"gcc", "-dumpfullversion")) != "15.2.0\n" {
		log.Fatal("expected RISC-V GCC 15.2.0")
	}
	data, err := os.ReadFile("landing/examples.json")
	check(err)
	var examples []struct {
		ID, Repo, Base, Head string
		Number               int
	}
	check(json.Unmarshal(data, &examples))
	for _, e := range examples {
		if e.ID != "ch32fun" || e.Repo != repo || e.Number != 289 {
			continue
		}
		base, a := capture(e.Base, 1)
		head, b := capture(e.Head, 2)
		comparison := fw.Compare(a, b, nil, nil)
		symbols := append(comparison.Increases, comparison.Decreases...)

		if len(symbols) == 0 {
			log.Fatal("no comparable symbols")
		}
		for _, s := range symbols {
			if s.Path != app+"i2c_slave.h" && s.Path != app+"i2c_slave.c" || s.Line <= 0 || s.After == nil {
				log.Fatalf("unexpected symbol %q", s.Name)
			}
		}
		out := json.NewEncoder(os.Stdout)
		out.SetIndent("", "  ")
		check(out.Encode(struct {
			Base, Head build
			Symbols    []fw.SymbolChange
		}{base, head, symbols}))
		return
	}
	log.Fatal("missing example")
}
