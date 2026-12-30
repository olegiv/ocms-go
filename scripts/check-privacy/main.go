// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Command check-privacy checks Git objects, including files hidden by ignore
// rules. Never print matching text or pass it as a command-line argument.
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

type scanner struct {
	wiki string
	seen map[string]bool
}

var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

func git(dir string, args ...string) ([]byte, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if dir != "." {
		// A hook exports the parent repository's index and object directory.
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	}
	return c.Output()
}

func check(file string, data []byte) error {
	// UTF-16 files are common in exported configuration and scripts.
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		var order binary.ByteOrder = binary.LittleEndian
		if data[0] == 0xfe {
			order = binary.BigEndian
		}
		if len(data)%2 != 0 {
			return fmt.Errorf("%q: incomplete UTF-16 text", file)
		}
		units := make([]uint16, len(data)/2-1)
		for i := range units {
			units[i] = order.Uint16(data[2*i+2:])
		}
		data = []byte(string(utf16.Decode(units)))
	}
	if bytes.IndexByte(data, 0) >= 0 {
		switch strings.ToLower(path.Ext(file)) {
		case ".jpg", ".jpeg", ".png", ".gif", ".ico", ".pdf", ".woff", ".woff2", ".ttf", ".webp", ".avif", ".zip", ".gz", ".mmdb", ".wasm", ".mp4":
			return nil
		}
		// A NUL can separate fields or pad consecutive characters.
		if err := checkText(file, bytes.ReplaceAll(data, []byte{0}, []byte{' '})); err != nil {
			return err
		}
		// Also cover ASCII text in BOM-less UTF-16 and NUL-padded exports.
		data = bytes.ReplaceAll(data, []byte{0}, nil)
	}
	return checkText(file, data)
}

func checkText(file string, data []byte) error {
	// A shell command can span several physical lines. Check the joined
	// command as well, keeping the first line number for diagnostics.
	var command []byte
	var start int
	i := 0
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		i++
		part := bytes.TrimSuffix(line, []byte{'\r'})
		if bytes.HasSuffix(part, []byte{'\\'}) {
			if start == 0 {
				start = i
			}
			command = append(command, part[:len(part)-1]...)
		} else if start != 0 {
			if flyCommand.Match(append(command, part...)) {
				return fmt.Errorf("%q line %d: embedded deployment target", file, start)
			}
			command, start = nil, 0
		}
		if why := violation(file, line); why != "" {
			return fmt.Errorf("%q line %d: %s", file, i, why)
		}
	}
	if start != 0 && flyCommand.Match(command) {
		return fmt.Errorf("%q line %d: embedded deployment target", file, start)
	}
	return nil
}

// Read each distinct (path, blob) pair once across the incoming revisions.
// Use NUL-delimited names so filenames cannot affect Git options or parsing.
func (s scanner) tree(dir, rev string) (err error) {
	args := []string{"ls-tree", "-rz", rev}
	if rev == "" {
		args = []string{"ls-files", "--stage", "-z"}
	}
	entries, err := git(dir, args...)
	if err != nil {
		return fmt.Errorf("read tree %s: %w", rev, err)
	}
	var names []string
	var ids strings.Builder
	for record := range bytes.SplitSeq(entries, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, name, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 {
			return errors.New("invalid Git index entry")
		}
		oid := fields[2]
		if rev == "" {
			if fields[2] != "0" {
				return errors.New("unmerged Git index")
			}
			oid = fields[1]
		}
		key := dir + "\x00" + name + "\x00" + oid
		if s.seen[key] {
			continue
		}
		s.seen[key] = true
		if pathViolation(name) {
			return errors.New("private deployment filename or unexpected profile in tree (inspect the changed paths locally)")
		}
		if fields[0] == "160000" {
			if name == "wiki" && dir == "." {
				if s.wiki == "" {
					s.wiki = "wiki"
				}
				// An empty submodule directory can resolve to the parent repo.
				prefix, e := git(s.wiki, "rev-parse", "--show-prefix")
				if e != nil || len(bytes.TrimSpace(prefix)) != 0 {
					return errors.New("wiki checkout required for pinned content (initialize the submodule or supply -wiki)")
				}
				if err := s.tree(s.wiki, oid); err != nil {
					return fmt.Errorf("wiki %s: %w", oid, err)
				}
			}
			continue
		}
		ids.WriteString(oid + "\n")
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	c := exec.Command("git", "-C", dir, "cat-file", "--batch")
	if dir != "." {
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	}
	c.Stdin = strings.NewReader(ids.String())
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer func() {
		_ = out.Close()
		if waitErr := c.Wait(); err == nil {
			err = waitErr
		}
	}()
	r := bufio.NewReader(out)
	for _, name := range names {
		header, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		parts := strings.Fields(header)
		if len(parts) != 3 || parts[1] != "blob" {
			return errors.New("missing Git blob")
		}
		size, err := strconv.Atoi(parts[2])
		if err != nil || size < 0 || size > 100<<20 {
			return errors.New("invalid or oversized Git blob")
		}
		data := make([]byte, size+1)
		if _, err = io.ReadFull(r, data); err != nil {
			return err
		}
		if err = check(name, data[:size]); err != nil {
			if rev == "" {
				return fmt.Errorf("staged index: %w", err)
			}
			return fmt.Errorf("revision %s: %w", rev, err)
		}
	}
	return nil
}

func (s scanner) run(staged bool, base string) error {
	if staged {
		return s.tree(".", "")
	}
	if err := s.tree(".", "HEAD"); err != nil {
		return err
	}
	args := []string{"log", "--format=%H%x00%B%x00"}
	switch {
	case base == "" || base == strings.Repeat("0", 40):
		args = append(args, "-1", "HEAD")
	case !sha.MatchString(base):
		return errors.New("invalid comparison commit")
	default:
		args = append(args, base+"..HEAD")
	}
	log, err := git(".", args...)
	if err != nil {
		return fmt.Errorf("read incoming history: %w", err)
	}
	fields := bytes.Split(log, []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		rev := strings.TrimSpace(string(fields[i]))
		if !sha.MatchString(rev) {
			return errors.New("invalid commit record")
		}
		if err := check("commit-message.txt", fields[i+1]); err != nil {
			return fmt.Errorf("revision %s: %w", rev, err)
		}
		if err := s.tree(".", rev); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	staged := flag.Bool("staged", false, "check the index instead of HEAD")
	base := flag.String("base", "", "also check commits after this Git SHA")
	wiki := flag.String("wiki", "", "wiki repository for pinned revisions (defaults to wiki/)")
	flag.Parse()
	s := scanner{wiki: *wiki, seen: map[string]bool{}}
	if err := s.run(*staged, *base); err != nil {
		fmt.Fprintln(os.Stderr, "Privacy check failed:", err)
		os.Exit(1)
	}
	fmt.Println("Privacy check passed.")
}
