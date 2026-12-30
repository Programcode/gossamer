package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

// Code is minified in a process of its own. The parser recurses, so a page can
// nest code deep enough to overflow its stack, and Go can't recover from that.
const minifierEnv = "GOSSAMER_MINIFIER"

func init() {
	if os.Getenv(minifierEnv) != "" {
		serveMinifier(os.Stdin, os.Stdout)
		os.Exit(0)
	}
}

func esbuild(k textKind, b []byte) []byte {
	l := api.LoaderJS
	if k == kindCSS {
		l = api.LoaderCSS
	}
	// Names stay: AngularJS and others read a function's parameters from its source.
	r := api.Transform(string(b), api.TransformOptions{
		Loader: l, MinifyWhitespace: true, MinifySyntax: k == kindCSS,
		LegalComments: api.LegalCommentsNone, Target: api.ESNext, Charset: api.CharsetASCII, LogLevel: api.LogLevelSilent,
	})
	if len(r.Errors) > 0 {
		return nil
	}
	return r.Code
}

func writeJob(w io.Writer, k textKind, b []byte) error {
	h := binary.LittleEndian.AppendUint32([]byte{byte(k)}, uint32(len(b)))
	_, err := w.Write(append(h, b...))
	return err
}

func readJob(r io.Reader) (k textKind, b []byte, err error) {
	var h [5]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	n := binary.LittleEndian.Uint32(h[1:])
	if n > 8*maxText {
		return 0, nil, errors.New("too large")
	}
	b = make([]byte, n)
	_, err = io.ReadFull(r, b)
	return textKind(h[0]), b, err
}

// serveMinifier runs until its parent closes the pipe or stops asking.
func serveMinifier(r io.Reader, w io.Writer) {
	debug.SetMaxStack(64 << 20)
	idle := time.AfterFunc(time.Minute, func() { os.Exit(0) })
	in := bufio.NewReader(r)
	for {
		k, b, err := readJob(in)
		if err != nil {
			return
		}
		idle.Stop()
		if writeJob(w, k, esbuild(k, b)) != nil {
			return
		}
		idle.Reset(time.Minute)
	}
}

type minifier struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

// Each slot holds a running helper, or nil.
var minifiers = func() chan *minifier {
	c := make(chan *minifier, 3)
	for range cap(c) {
		c <- nil
	}
	return c
}()

func startMinifier() (*minifier, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	m := &minifier{cmd: exec.Command(self)}
	m.cmd.Env = append(os.Environ(), minifierEnv+"=1", "GOMAXPROCS=2")
	if m.in, err = m.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := m.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	m.out = bufio.NewReader(out)
	return m, m.cmd.Start()
}

func (m *minifier) stop() {
	m.cmd.Process.Kill()
	m.in.Close()
	m.cmd.Wait()
}

func (m *minifier) do(k textKind, b []byte) ([]byte, error) {
	limit := time.AfterFunc(15*time.Second, func() { m.cmd.Process.Kill() })
	defer limit.Stop()
	if err := writeJob(m.in, k, b); err != nil {
		return nil, err
	}
	_, out, err := readJob(m.out)
	return out, err
}

// minifyCode returns nothing when the code can't be minified.
func minifyCode(k textKind, b []byte) []byte {
	m := <-minifiers
	defer func() { minifiers <- m }()
	for {
		fresh := m == nil
		if fresh {
			var err error
			if m, err = startMinifier(); err != nil {
				m = nil
				return nil
			}
		}
		out, err := m.do(k, b)
		if err == nil {
			return out
		}
		m.stop()
		m = nil
		if fresh {
			return nil // this code brought it down
		}
		// It had gone to sleep.
	}
}
