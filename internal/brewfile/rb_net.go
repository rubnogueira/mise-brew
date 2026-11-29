package brewfile

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

// Sockets, Timeout, digests and random bytes for formula code
// (formula_build.rb's TCPServer, TCPSocket, Timeout, Digest, SecureRandom).

// mbNet is __mb_net(op, ...): "listen" (host, port) → [listener, port];
// "accept" (listener) → io; "close" (listener); "connect" (host, port) → io.
func (in *rbInterp) mbNet(args []rbValue, line int) rbValue {
	in.procTable()
	if in.listeners == nil {
		in.listeners = map[int64]net.Listener{}
	}
	op := in.toS(args[0])
	addr := func() string {
		host := "127.0.0.1"
		if len(args) > 1 && args[1] != nil {
			host = in.toS(args[1])
		}
		port := "0"
		if len(args) > 2 && args[2] != nil {
			port = in.toS(args[2])
		}
		return net.JoinHostPort(host, port)
	}
	netErr := func(err error) {
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			in.raise("Errno::ECONNREFUSED", line, "Connection refused - connect(2) for %s", addr())
		case errors.Is(err, syscall.EADDRINUSE):
			in.raise("Errno::EADDRINUSE", line, "Address already in use - bind(2) for %s", addr())
		case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			in.raise("Errno::EACCES", line, "Permission denied - socket(2) - inet")
		case errors.Is(err, syscall.EHOSTUNREACH):
			in.raise("Errno::EHOSTUNREACH", line, "No route to host - connect(2) for %s", addr())
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			in.raise("Errno::ETIMEDOUT", line, "Connection timed out - connect(2) for %s", addr())
		}
		in.raise("SocketError", line, "%v", err)
	}
	switch op {
	case "listen_unix", "connect_unix": // (path)
		path := in.resolve(in.toS(args[1]))
		var c net.Conn
		var err error
		if op == "listen_unix" {
			l, err := net.Listen("unix", path)
			if err != nil {
				in.fsErr(line, err)
			}
			in.nextIO++
			in.listeners[in.nextIO] = l
			return in.nextIO
		}
		in.blocking(func() { c, err = net.Dial("unix", path) })
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) {
				in.raise("Errno::ECONNREFUSED", line, "Connection refused - connect(2) for %s", path)
			}
			in.fsErr(line, err)
		}
		f := readerIO(c, c)
		f.w = c
		return in.newIO(f)
	case "listen":
		l, err := net.Listen("tcp", addr())
		if err != nil {
			netErr(err)
		}
		in.nextIO++
		in.listeners[in.nextIO] = l
		_, port, _ := net.SplitHostPort(l.Addr().String())
		p, _ := strconv.Atoi(port)
		return &rbArray{v: []rbValue{in.nextIO, int64(p)}}
	case "accept":
		id, _ := args[1].(int64)
		l := in.listeners[id]
		if l == nil {
			in.raise("IOError", line, "closed stream")
		}
		var c net.Conn
		var err error
		in.blocking(func() { c, err = l.Accept() })
		if err != nil {
			in.raise("IOError", line, "%v", err)
		}
		f := readerIO(c, c)
		f.w = c
		return in.newIO(f)
	case "close":
		id, _ := args[1].(int64)
		if l := in.listeners[id]; l != nil {
			l.Close()
			delete(in.listeners, id)
		}
		return nil
	case "connect":
		limit := 30 * time.Second
		if w := in.waitLimit(); w > 0 && w < limit {
			limit = w
		}
		var c net.Conn
		var err error
		a := addr()
		in.blocking(func() { c, err = net.DialTimeout("tcp", a, limit) })
		if err != nil {
			netErr(err)
		}
		f := readerIO(c, c)
		f.w = c
		return in.newIO(f)
	}
	in.raise("ArgumentError", line, "unknown __mb_net operation %q", op)
	return nil
}

// mbDeadline is __mb_deadline(seconds): sets Timeout.timeout's deadline
// (nil clears it) and returns the previous one, for restoring.
func (in *rbInterp) mbDeadline(args []rbValue) rbValue {
	var prev rbValue
	if !in.deadline.IsZero() {
		prev = float64(in.deadline.UnixNano()) / 1e9
	}
	switch v := args[0].(type) {
	case nil:
		in.deadline = time.Time{}
	case int64:
		in.deadline = time.Now().Add(time.Duration(v) * time.Second)
	case float64:
		in.deadline = time.Now().Add(time.Duration(v * float64(time.Second)))
	}
	if len(args) > 1 { // restoring an absolute deadline
		if at, ok := args[1].(float64); ok {
			in.deadline = time.Unix(0, int64(at*1e9))
		}
	}
	return prev
}

// mbDigest is __mb_digest(algorithm, data, file?) → hex digest.
func (in *rbInterp) mbDigest(args []rbValue, line int) rbValue {
	var h hash.Hash
	switch in.toS(args[0]) {
	case "SHA256":
		h = sha256.New()
	case "SHA512":
		h = sha512.New()
	case "SHA384":
		h = sha512.New384()
	case "SHA1":
		h = sha1.New()
	case "MD5":
		h = md5.New()
	default:
		in.raise("ArgumentError", line, "unsupported digest %s", in.toS(args[0]))
	}
	if len(args) > 2 && truthy(args[2]) {
		f, err := os.Open(in.resolve(in.toS(args[1])))
		in.fsErr(line, err)
		defer f.Close()
		_, _ = io.Copy(h, f)
	} else {
		h.Write([]byte(in.toS(args[1])))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// mbRandom is __mb_random(n) → n random bytes as hex.
func (in *rbInterp) mbRandom(args []rbValue) rbValue {
	n, _ := args[0].(int64)
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
