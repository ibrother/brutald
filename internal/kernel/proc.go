// Package kernel talks to the tcp-brutal kernel module (/proc/net/tcp_brutal/rules)
// and manages the matching `congctl lock brutal` routes (proto 233).
package kernel

import (
	"bufio"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Rule is one line of /proc/net/tcp_brutal/rules.
type Rule struct {
	Prefix netip.Prefix
	Rate   uint64 // bytes per second
}

// Proc is the rules file. Each command is a single write(2), as the module requires.
type Proc struct {
	Path string
	Gain uint32 // tenths; 0 = kernel default
	Lock bool
}

// writeError marks a failure of the write itself (as opposed to opening the file), so
// that ENOENT from the module ("no such rule") is not confused with a missing proc file.
type writeError struct{ error }

func (e writeError) Unwrap() error { return e.error }

func (p *Proc) write(cmd string) error {
	f, err := os.OpenFile(p.Path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, werr := f.Write([]byte(cmd))
	cerr := f.Close()
	if werr != nil {
		return writeError{fmt.Errorf("%q: %w", cmd, werr)}
	}
	return cerr
}

func (p *Proc) Add(r Rule) error {
	cmd := fmt.Sprintf("add %s rate=%d", r.Prefix, r.Rate)
	if p.Gain > 0 {
		cmd += fmt.Sprintf(" gain=%d", p.Gain)
	}
	if !p.Lock {
		cmd += " nolock"
	}
	return p.write(cmd)
}

// Del removes a rule. A rule the kernel no longer has counts as deleted.
func (p *Proc) Del(pf netip.Prefix) error {
	err := p.write("del " + pf.String())
	var we writeError
	if errors.As(err, &we) && errors.Is(we, syscall.ENOENT) {
		return nil
	}
	return err
}

func (p *Proc) Flush() error { return p.write("flush") }

// Read returns the rules currently loaded in the kernel. A missing file is an error
// (module not loaded); an empty file yields an empty slice.
func (p *Proc) Read() ([]Rule, error) {
	f, err := os.Open(p.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseRules(bufio.NewScanner(f))
}

func ParseRules(sc *bufio.Scanner) ([]Rule, error) {
	var out []Rule
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Rule
		var haveDst, haveRate bool
		for _, tok := range strings.Fields(line) {
			k, v, ok := strings.Cut(tok, "=")
			if !ok {
				continue
			}
			switch k {
			case "dst":
				pf, err := netip.ParsePrefix(v)
				if err != nil {
					a, aerr := netip.ParseAddr(v)
					if aerr != nil {
						return nil, fmt.Errorf("bad dst in %q: %w", line, err)
					}
					pf = netip.PrefixFrom(a, a.BitLen())
				}
				r.Prefix, haveDst = pf, true
			case "rate":
				n, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("bad rate in %q: %w", line, err)
				}
				r.Rate, haveRate = n, true
			}
		}
		if !haveDst || !haveRate {
			return nil, fmt.Errorf("unparsable rule line %q", line)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}
