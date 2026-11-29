package cli

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// The ELF edits keg relocation makes (os/linux/elf.rb's patch!, which
// Homebrew does with patchelf.rb): a file's run path (DT_RUNPATH, or
// DT_RPATH) and interpreter (PT_INTERP). A new value no longer than the old
// one is written in place, NUL-padded, as patchelf does when it fits; a
// longer one needs the dynamic string table or interpreter moved into a new
// segment, which is left to the patchelf program.

type elfLinkage struct {
	dynamic   bool
	rpath     string
	rpathOff  int64 // file offset of the run path string, -1 when there is none
	interp    string
	interpOff int64 // file offset of PT_INTERP's string, -1 without one
	interpCap int64 // its size in the file, NUL included
	rpathCap  int64 // bytes available in place for the run path, NUL included
}

func readELFLinkage(path string) (*elfLinkage, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	l := &elfLinkage{rpathOff: -1, interpOff: -1}
	for _, p := range f.Progs {
		switch p.Type {
		case elf.PT_INTERP:
			b := make([]byte, p.Filesz)
			if _, err := p.ReadAt(b, 0); err == nil {
				l.interp = string(bytes.TrimRight(b, "\x00"))
				l.interpOff, l.interpCap = int64(p.Off), int64(p.Filesz)
			}
		case elf.PT_DYNAMIC:
			l.dynamic = true
		}
	}
	if !l.dynamic {
		return l, nil
	}
	ds := f.Section(".dynamic")
	if ds == nil {
		return l, nil
	}
	data, err := ds.Data()
	if err != nil {
		return l, nil
	}
	var strtab, rpathIdx, runpathIdx uint64
	hasRpath, hasRunpath := false, false
	entSize := 16
	if f.Class == elf.ELFCLASS32 {
		entSize = 8
	}
	for i := 0; i+entSize <= len(data); i += entSize {
		var tag, val uint64
		if f.Class == elf.ELFCLASS64 {
			tag, val = f.ByteOrder.Uint64(data[i:]), f.ByteOrder.Uint64(data[i+8:])
		} else {
			tag, val = uint64(f.ByteOrder.Uint32(data[i:])), uint64(f.ByteOrder.Uint32(data[i+4:]))
		}
		switch elf.DynTag(tag) {
		case elf.DT_NULL:
			i = len(data)
		case elf.DT_STRTAB:
			strtab = val
		case elf.DT_RPATH:
			rpathIdx, hasRpath = val, true
		case elf.DT_RUNPATH:
			runpathIdx, hasRunpath = val, true
		}
	}
	idx := rpathIdx
	if hasRunpath {
		idx = runpathIdx
	}
	if !hasRpath && !hasRunpath {
		return l, nil
	}
	// the string table's file offset, from the segment holding its address
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && strtab >= p.Vaddr && strtab < p.Vaddr+p.Filesz {
			off := int64(p.Off + (strtab - p.Vaddr) + idx)
			raw, err := os.ReadFile(path)
			if err != nil || off >= int64(len(raw)) {
				return l, nil
			}
			end := bytes.IndexByte(raw[off:], 0)
			if end < 0 {
				return l, nil
			}
			l.rpath, l.rpathOff = string(raw[off:off+int64(end)]), off
			l.rpathCap = int64(end) + 1
			return l, nil
		}
	}
	return l, nil
}

// patchELF sets interp and rpath ("" leaves either alone).
func patchELF(path string, l *elfLinkage, interp, rpath string) error {
	fits := (interp == "" || int64(len(interp))+1 <= l.interpCap) && (rpath == "" || int64(len(rpath))+1 <= l.rpathCap)
	if !fits {
		pe := patchelfProgram()
		if pe == "" {
			return fmt.Errorf("%s: the new run path or interpreter is longer than the old one; relocating it needs patchelf (brew install patchelf)", path)
		}
		args := []string{}
		if interp != "" {
			args = append(args, "--set-interpreter", interp)
		}
		if rpath != "" {
			args = append(args, "--set-rpath", rpath)
		}
		if out, err := exec.Command(pe, append(args, path)...).CombinedOutput(); err != nil {
			return fmt.Errorf("patchelf %s: %v: %s", path, err, out)
		}
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	put := func(off, capacity int64, s string) error {
		b := make([]byte, capacity)
		copy(b, s)
		_, err := f.WriteAt(b, off)
		return err
	}
	if interp != "" && l.interpOff >= 0 {
		if err := put(l.interpOff, l.interpCap, interp); err != nil {
			return err
		}
	}
	if rpath != "" && l.rpathOff >= 0 {
		if err := put(l.rpathOff, l.rpathCap, rpath); err != nil {
			return err
		}
	}
	return nil
}

func patchelfProgram() string {
	if p, err := exec.LookPath("patchelf"); err == nil {
		return p
	}
	if p := filepath.Join(paths.OptDir(), "patchelf", "bin", "patchelf"); paths.FileExists(p) {
		return p
	}
	return ""
}

// isELF reports whether path starts with the ELF magic.
func isELF(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var m [4]byte
	if _, err := f.Read(m[:]); err != nil {
		return false
	}
	return m == [4]byte{0x7f, 'E', 'L', 'F'}
}

var _ = binary.LittleEndian
