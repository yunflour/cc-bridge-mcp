package core

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// BuildMinimalSQLiteSingleTableDB builds a valid 2-page (8192-byte) SQLite3 database file
// containing a single user table on page 2 with TEXT columns, for zero-dependency unit tests.
func BuildMinimalSQLiteSingleTableDB(tableName string, colNames []string, rows [][]string) []byte {
	const pageSize = 4096
	db := make([]byte, pageSize*2)

	// 100-byte SQLite3 file header on page 1
	copy(db[0:16], "SQLite format 3\x00")
	binary.BigEndian.PutUint16(db[16:18], pageSize)
	db[18] = 1 // write version
	db[19] = 1 // read version
	db[20] = 0 // reserved space
	db[21] = 64
	db[22] = 32
	db[23] = 32
	binary.BigEndian.PutUint32(db[28:32], 2) // 2 pages
	binary.BigEndian.PutUint32(db[40:44], 1) // schema cookie
	binary.BigEndian.PutUint32(db[44:48], 4) // schema format 4
	binary.BigEndian.PutUint32(db[56:60], 1) // UTF-8

	encodeVarint := func(v uint64) []byte {
		if v <= 0x7f {
			return []byte{byte(v)}
		}
		var tmp [9]byte
		n := 0
		for x := v; x > 0; x >>= 7 {
			tmp[n] = byte(x & 0x7f)
			n++
		}
		out := make([]byte, n)
		for i := 0; i < n; i++ {
			b := tmp[n-1-i]
			if i < n-1 {
				b |= 0x80
			}
			out[i] = b
		}
		return out
	}

	encodeRecord := func(types []uint64, bodies [][]byte) []byte {
		var hdr []byte
		for _, t := range types {
			hdr = append(hdr, encodeVarint(t)...)
		}
		totalHdrLen := uint64(len(hdr) + 1)
		if totalHdrLen > 127 {
			totalHdrLen = uint64(len(hdr) + 2)
		}
		rec := append(encodeVarint(totalHdrLen), hdr...)
		for _, b := range bodies {
			rec = append(rec, b...)
		}
		return rec
	}

	writeLeafCells := func(page []byte, hdrOff int, records [][]byte) {
		page[hdrOff] = 0x0d // leaf table b-tree
		binary.BigEndian.PutUint16(page[hdrOff+3:hdrOff+5], uint16(len(records)))
		cellEnd := pageSize
		for i, rec := range records {
			var cell []byte
			cell = append(cell, encodeVarint(uint64(len(rec)))...)
			cell = append(cell, encodeVarint(uint64(i+1))...)
			cell = append(cell, rec...)
			cellEnd -= len(cell)
			copy(page[cellEnd:], cell)
			ptrOff := hdrOff + 8 + i*2
			binary.BigEndian.PutUint16(page[ptrOff:ptrOff+2], uint16(cellEnd))
		}
		binary.BigEndian.PutUint16(page[hdrOff+5:hdrOff+7], uint16(cellEnd))
	}

	// Page 1: sqlite_schema row for tableName at rootpage=2
	colDefs := make([]string, len(colNames))
	for i, c := range colNames {
		colDefs[i] = c + " TEXT"
	}
	createSQL := "CREATE TABLE " + tableName + " (" + strings.Join(colDefs, ", ") + ")"
	schemaRec := encodeRecord(
		[]uint64{
			uint64(len("table")*2 + 13),
			uint64(len(tableName)*2 + 13),
			uint64(len(tableName)*2 + 13),
			1, // int8 rootpage = 2
			uint64(len(createSQL)*2 + 13),
		},
		[][]byte{
			[]byte("table"),
			[]byte(tableName),
			[]byte(tableName),
			{2},
			[]byte(createSQL),
		},
	)
	writeLeafCells(db[0:pageSize], 100, [][]byte{schemaRec})

	// Page 2: table rows
	rowRecs := make([][]byte, 0, len(rows))
	for _, r := range rows {
		ts := make([]uint64, len(colNames))
		bs := make([][]byte, len(colNames))
		for i := range colNames {
			var val string
			if i < len(r) {
				val = r[i]
			}
			ts[i] = uint64(len(val)*2 + 13)
			bs[i] = []byte(val)
		}
		rowRecs = append(rowRecs, encodeRecord(ts, bs))
	}
	writeLeafCells(db[pageSize:pageSize*2], 0, rowRecs)
	return db
}

func TestQuerySQLiteTableMinimalAndRealCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mini.db")
	raw := BuildMinimalSQLiteSingleTableDB(
		"mcp_servers",
		[]string{"id", "name", "server_config"},
		[][]string{
			{"s1", "jadx", `{"command":"uv","args":["run","jadx.py"]}`},
			{"s2", "ida", `{"url":"http://127.0.0.1:13337/mcp"}`},
		},
	)
	if err := os.WriteFile(dbPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var got [][]string
	err := QuerySQLiteTable(dbPath, "mcp_servers", []string{"id", "name", "server_config"}, func(vals []string) bool {
		cp := append([]string(nil), vals...)
		got = append(got, cp)
		return true
	})
	if err != nil {
		t.Fatalf("QuerySQLiteTable failed: %v", err)
	}
	if len(got) != 2 || got[0][1] != "jadx" || got[1][1] != "ida" {
		t.Fatalf("unexpected rows: %+v", got)
	}

	// If sqlite3 CLI is available on host, also test WAL mode + multi-page overflow payload!
	sqliteBin := `E:\andiod\andriod-sdk\platform-tools\sqlite3.exe`
	if _, err := os.Stat(sqliteBin); err != nil {
		if p, lerr := exec.LookPath("sqlite3"); lerr == nil {
			sqliteBin = p
		} else {
			sqliteBin = ""
		}
	}
	if sqliteBin != "" {
		walDB := filepath.Join(t.TempDir(), "wal_test.db")
		bigPayload := strings.Repeat("overflow-json-segment-", 400) // ~8.8 KB (> 4KB page)
		sqlScript := "PRAGMA journal_mode=WAL;\n" +
			"CREATE TABLE `session` (`id` INTEGER PRIMARY KEY, `title` TEXT NOT NULL, `big` TEXT, `time_updated` INTEGER NOT NULL);\n" +
			"INSERT INTO session (id, title, big, time_updated) VALUES (42, 'hello-wal', '" + bigPayload + "', 1765432100123);\n"
		cmd := exec.Command(sqliteBin, walDB, sqlScript)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 CLI setup failed: %v (%s)", err, string(out))
		}
		var walRows [][]string
		if err := QuerySQLiteTable(walDB, "session", []string{"id", "title", "big", "time_updated"}, func(vals []string) bool {
			walRows = append(walRows, append([]string(nil), vals...))
			return true
		}); err != nil {
			t.Fatalf("QuerySQLiteTable on WAL DB failed: %v", err)
		}
		if len(walRows) != 1 || walRows[0][0] != "42" || walRows[0][1] != "hello-wal" || walRows[0][2] != bigPayload || walRows[0][3] != "1765432100123" {
			t.Fatalf("unexpected WAL row: count=%d", len(walRows))
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		if ocDB := filepath.Join(home, ".local", "share", "opencode", "opencode.db"); fileExistsForTest(ocDB) {
			count := 0
			if err := QuerySQLiteTable(ocDB, "session", []string{"id", "title", "directory", "time_updated"}, func(vals []string) bool {
				if vals[0] != "" {
					count++
				}
				return true
			}); err != nil {
				t.Fatalf("real opencode.db scan failed: %v", err)
			}
			t.Logf("opencode.db scanned %d sessions", count)
		}
		if cxDB := filepath.Join(home, ".codex", "state_5.sqlite"); fileExistsForTest(cxDB) {
			seen := map[string]struct{}{}
			count := 0
			if err := QuerySQLiteTable(cxDB, "threads", []string{"cwd"}, func(vals []string) bool {
				count++
				if vals[0] != "" {
					seen[vals[0]] = struct{}{}
				}
				return true
			}); err != nil {
				t.Fatalf("real state_5.sqlite scan failed: %v", err)
			}
			t.Logf("state_5.sqlite scanned %d threads (%d distinct cwds)", count, len(seen))
		}
	}
}

func fileExistsForTest(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func TestSQLiteTableLevelIntegerPrimaryKeyAndConfigAuthFixes(t *testing.T) {
	// 1. SQLite table-level PRIMARY KEY (id) and CONSTRAINT pk PRIMARY KEY (id) on INTEGER columns
	sqliteBin := `E:\andiod\andriod-sdk\platform-tools\sqlite3.exe`
	if _, err := os.Stat(sqliteBin); err != nil {
		if p, lerr := exec.LookPath("sqlite3"); lerr == nil {
			sqliteBin = p
		} else {
			sqliteBin = ""
		}
	}
	if sqliteBin != "" {
		pkDB := filepath.Join(t.TempDir(), "table_pk.db")
		sqlScript := "CREATE TABLE t1 (id INTEGER NOT NULL, name TEXT, PRIMARY KEY (id));\n" +
			"INSERT INTO t1 (id, name) VALUES (101, 'alpha');\n" +
			"CREATE TABLE t2 (name TEXT, id INTEGER, CONSTRAINT pk_t2 PRIMARY KEY (`id`));\n" +
			"INSERT INTO t2 (id, name) VALUES (202, 'beta');\n"
		if out, err := exec.Command(sqliteBin, pkDB, sqlScript).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 setup failed: %v (%s)", err, string(out))
		}
		var rows1, rows2 [][]string
		if err := QuerySQLiteTable(pkDB, "t1", []string{"id", "name"}, func(vals []string) bool {
			rows1 = append(rows1, append([]string(nil), vals...))
			return true
		}); err != nil {
			t.Fatalf("QuerySQLiteTable t1: %v", err)
		}
		if len(rows1) != 1 || rows1[0][0] != "101" || rows1[0][1] != "alpha" {
			t.Fatalf("expected rowid alias 101 for table-level PRIMARY KEY (id), got %+v", rows1)
		}
		if err := QuerySQLiteTable(pkDB, "t2", []string{"id", "name"}, func(vals []string) bool {
			rows2 = append(rows2, append([]string(nil), vals...))
			return true
		}); err != nil {
			t.Fatalf("QuerySQLiteTable t2: %v", err)
		}
		if len(rows2) != 1 || rows2[0][0] != "202" || rows2[0][1] != "beta" {
			t.Fatalf("expected rowid alias 202 for CONSTRAINT PRIMARY KEY (id), got %+v", rows2)
		}
	}

	// 2. WriteDotEnv / ParseDotEnv round-trip with Windows paths containing spaces + \n / \r / \t segments
	envPath := filepath.Join(t.TempDir(), ".env")
	wantRoots := `C:\Program Files\nodejs;E:\My Work\repo\tools`
	wantMulti := "line1\r\nline2\tend"
	if err := WriteDotEnv(envPath, map[string]string{
		"LOCAL_CONTROL_ROOTS": wantRoots,
		"MULTI_NOTE":          wantMulti,
	}); err != nil {
		t.Fatalf("WriteDotEnv: %v", err)
	}
	parsed, err := ParseDotEnv(envPath)
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	if parsed["LOCAL_CONTROL_ROOTS"] != wantRoots {
		t.Fatalf("ParseDotEnv corrupted Windows path: got %q, want %q", parsed["LOCAL_CONTROL_ROOTS"], wantRoots)
	}
	if parsed["MULTI_NOTE"] != wantMulti {
		t.Fatalf("ParseDotEnv multiline mismatch: got %q, want %q", parsed["MULTI_NOTE"], wantMulti)
	}

	// 3. UTF-8 boundary-safe head/tail truncation
	zh := "中文测试字符串用于检查UTF8截断边界安全性"
	for limit := 1; limit <= len(zh); limit++ {
		head, _ := TruncateUTF8Bytes(zh, limit)
		if !utf8.ValidString(head) || len(head) > limit {
			t.Fatalf("TruncateUTF8Bytes(%d) invalid UTF-8 or length: %q", limit, head)
		}
		tail := TrimUTF8TailBytes(zh, limit)
		if !utf8.ValidString(tail) || len(tail) > limit {
			t.Fatalf("TrimUTF8TailBytes(%d) invalid UTF-8 or length: %q", limit, tail)
		}
	}

	// 4. Explicit CLI overrides survive Reload(true)
	cfgDir := t.TempDir()
	_ = WriteDotEnv(filepath.Join(cfgDir, ".env"), map[string]string{
		"ALLOW_WRITES": "1",
		"ALLOW_SHELL":  "1",
		"SECRET_KEY":   "test-auth-secret-999",
	})
	rc := NewRuntimeConfigWithOverrides(cfgDir, map[string]string{
		"ALLOW_WRITES": "0",
		"ALLOW_SHELL":  "0",
	})
	if rc.State().AllowWrites || rc.State().AllowShell {
		t.Fatalf("expected CLI overrides to disable writes and shell initially")
	}
	rc.Reload(true)
	if rc.State().AllowWrites || rc.State().AllowShell {
		t.Fatalf("expected CLI overrides to survive Reload(true), got writes=%v shell=%v", rc.State().AllowWrites, rc.State().AllowShell)
	}

	// 5. AuthService: one-time WS ticket, lockout expiry reset, and OAuth redirect_uri validation
	auth := NewAuthService(rc)
	ticket := auth.IssueWSTicket()
	if !auth.ConsumeWSTicket(ticket) {
		t.Fatalf("expected first ConsumeWSTicket to succeed")
	}
	if auth.ConsumeWSTicket(ticket) {
		t.Fatalf("expected replayed ConsumeWSTicket to be rejected")
	}

	ip := "203.0.113.77"
	for i := 0; i < maxLoginFailures; i++ {
		auth.RecordLoginResult(ip, false)
	}
	if ok, _ := auth.CheckLoginRateLimit(ip); ok {
		t.Fatalf("expected IP to be locked after %d failures", maxLoginFailures)
	}
	// Simulate lockout expiry
	auth.mu.Lock()
	auth.failByIP[ip].LockedUntil = time.Now().Add(-time.Second)
	auth.mu.Unlock()
	auth.RecordLoginResult(ip, false) // 1 failure after lockout expired must reset counter to 1, not immediately re-lock
	if ok, _ := auth.CheckLoginRateLimit(ip); !ok {
		t.Fatalf("expected single failure after lockout expiry not to immediately re-lock IP")
	}

	// Register OAuth client and verify unregistered / javascript: redirect_uri is rejected
	regReq := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"TestClient","redirect_uris":["https://good.example.com/cb"]}`))
	regRec := httptest.NewRecorder()
	auth.HandleRegister(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("HandleRegister failed: %d %s", regRec.Code, regRec.Body.String())
	}
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)

	evilForm := url.Values{
		"client_id":    {regOut.ClientID},
		"redirect_uri": {"https://evil.example.com/steal"},
		"secret_key":   {"test-auth-secret-999"},
	}
	authReq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(evilForm.Encode()))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authRec := httptest.NewRecorder()
	auth.HandleAuthorize(authRec, authReq)
	if authRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unregistered redirect_uri, got %d", authRec.Code)
	}

	jsForm := url.Values{
		"client_id":    {"unregistered-client"},
		"redirect_uri": {"javascript:alert(1)"},
		"secret_key":   {"test-auth-secret-999"},
	}
	jsReq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(jsForm.Encode()))
	jsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	jsRec := httptest.NewRecorder()
	auth.HandleAuthorize(jsRec, jsReq)
	if jsRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for javascript: redirect_uri, got %d", jsRec.Code)
	}
}


