package restore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/ui"
)

func TestJournalTornLastLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	j.add(Entry{Op: opVolume, Name: "data"})
	j.close()
	// 写最后一条时断电：只写了一半。
	f, _ := os.OpenFile(journalPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"op":"bind","path":"/sr`)
	f.Close()
	entries, err := readJournal(dir)
	if err != nil || len(entries) != 2 || entries[1].Op != opVolume || committed(entries) {
		t.Fatalf("应忽略写了一半的最后一行：%+v %v", entries, err)
	}

	// 最后一行带换行符却解析失败（例如 opCommit 损坏）：必须报 ErrJournalDamaged，绝不能静默丢弃导致误回滚。
	f, _ = os.OpenFile(journalPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("\n")
	f.Close()
	if _, err := readJournal(dir); !errors.Is(err, ErrJournalDamaged) {
		t.Fatalf("带换行的损坏最后一行必须报错，不能静默忽略：%v", err)
	}
}

// 损坏或被篡改的事务日志若指向系统敏感目录或将备份路径指到回滚目录之外，读回时必须拒绝。
func TestJournalRejectsUnsafePathsAndExternalBackup(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
	}{
		{"写系统敏感目录", `{"op":"file","path":"/etc/sudoers.d/evil"}`},
		{"备份文件落在回滚目录之外", `{"op":"file","path":"/opt/app/compose.yml","existed":true,"backup":"/tmp/attacker-payload"}`},
		{"卷备份落在回滚目录之外", `{"op":"volume","name":"db","existed":true,"backup":"/tmp/attacker-vol.tar"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "rollback", "current")
			os.MkdirAll(dir, 0o700)
			os.WriteFile(journalPath(dir), []byte(`{"op":"start","pid":1}`+"\n"+tc.line+"\n"), 0o600)
			if _, err := readJournal(dir); !errors.Is(err, ErrJournalDamaged) {
				t.Fatalf("%s 应拒绝：%v", tc.name, err)
			}
		})
	}
}

func TestEntryJSON(t *testing.T) {
	e := Entry{Op: opRename, Name: "web", Networks: json.RawMessage(`{"appnet":{"IPAMConfig":{"IPv4Address":"10.0.0.2"}}}`)}
	b, _ := json.Marshal(e)
	var back Entry
	if err := json.Unmarshal(b, &back); err != nil || string(back.Networks) != string(e.Networks) {
		t.Errorf("日志记录应能原样读回：%s", b)
	}
}

// 只删除没启动的组时，日志里只留下这些组的改动（和开头的那条），之后再被强制结束也只会删它们。
func TestRewriteJournal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	j.group = "1"
	j.add(Entry{Op: opContainer, Name: "web"})
	j.group = "2"
	j.add(Entry{Op: opContainer, Name: "api"})
	j.add(Entry{Op: opVolume, Name: "keep", Group: "1"})
	j.close()
	entries, _ := readJournal(dir)
	var drop []Entry
	for _, e := range entries {
		if e.Op == opStart || e.Group == "2" {
			drop = append(drop, e)
		}
	}
	if len(drop) != 2 || entries[3].Group != "1" {
		t.Fatalf("组记录不对：%+v", entries)
	}
	if err := rewriteJournal(dir, drop); err != nil {
		t.Fatal(err)
	}
	back, _ := readJournal(dir)
	if len(back) != 2 || back[0].Op != opStart || back[1].Name != "api" || committed(back) {
		t.Fatalf("改写后的日志不对：%+v", back)
	}
}

// 日志中间有一条记录损坏时，不知道漏掉的是哪一处改动，不能当它不存在。
// 原地换内容的目录顶层东西极多时，记下它们名字的那一行可能很长：一行多长都要读得出来，不能因为超过
// 某个长度就把整份日志当成损坏（问题表 D13）。
func TestJournalLongLine(t *testing.T) {
	if testing.Short() {
		t.Skip("要写一行 64MB 以上的日志")
	}
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 300000)
	for i := range names {
		names[i] = fmt.Sprintf("%0250d", i) // 合计 75MB
	}
	disk := filepath.Join(dir, "disk")
	if err := j.add(Entry{Op: opContents, Path: disk, Backup: filepath.Join(disk, ".dockhop-old-x"), Meta: &FileMeta{}, Names: names}); err != nil {
		t.Fatal(err)
	}
	if err := j.add(Entry{Op: opVolume, Name: "data"}); err != nil {
		t.Fatal(err)
	}
	j.close()
	entries, err := readJournal(dir)
	if err != nil || len(entries) != 3 || entries[1].Op != opContents || len(entries[1].Names) != len(names) || entries[2].Op != opVolume {
		t.Fatalf("很长的一行应读得出来：%d 条 %v", len(entries), err)
	}
}

func TestJournalDamagedMiddleLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	j.add(Entry{Op: opVolume, Name: "data"})
	j.close()
	f, _ := os.OpenFile(journalPath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{\"op\":\"bind\",\"pa\x00\x00\n")
	f.WriteString(`{"op":"container","name":"web"}` + "\n")
	f.Close()
	if _, err := readJournal(dir); !errors.Is(err, ErrJournalDamaged) {
		t.Fatalf("中间损坏应报错：%v", err)
	}
	// 读得懂但不是日志记录的行也算损坏。
	os.WriteFile(journalPath(dir), []byte(`{"op":"start"}`+"\n"+`{"x":1}`+"\n"+`{"op":"commit"}`+"\n"), 0o600)
	if _, err := readJournal(dir); !errors.Is(err, ErrJournalDamaged) {
		t.Fatalf("没有 op 的记录应算损坏：%v", err)
	}
}

// 写日志时检查每种记录必须有的内容：缺了就报错，不写进日志，调用的地方也就不会接着动手；不认识的
// 记录类型同样不写。
func TestJournalChecksEntries(t *testing.T) {
	j, err := openJournal(filepath.Join(t.TempDir(), "rb"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	for _, c := range []struct {
		why string
		e   Entry
	}{
		{"没有 Path", Entry{Op: opBind}},
		{"原来就有，却没有备份", Entry{Op: opBind, Path: "/srv/data", Existed: true}},
		{"整个替换，备份却在目录里面", Entry{Op: opBind, Path: "/srv/data", Existed: true, Backup: "/srv/data/.dockhop-old-1"}},
		{"原地换内容，备份不在目录里面", Entry{Op: opContents, Path: "/srv/data", Backup: "/srv/.data.old", Meta: &FileMeta{}}},
		{"原地换内容，没记目录本身的属性", Entry{Op: opContents, Path: "/srv/data", Backup: "/srv/data/.dockhop-old-1"}},
		{"全部提交却带着保留的组", Entry{Op: opCommit, Names: []string{"1"}}},
		{"部分提交却没有保留的组", Entry{Op: opPartialCommit}},
		{"没有 ID 和备份的名字", Entry{Op: opRename, Name: "web"}},
		{"不认识的记录", Entry{Op: "bogus", Name: "x"}},
	} {
		if err := j.add(c.e); err == nil {
			t.Errorf("%s：%+v 应该写不进去", c.why, c.e)
		}
	}
	if err := j.add(Entry{Op: opBind, Path: "/srv/data", Existed: true, Backup: "/srv/.data.old"}); err != nil {
		t.Fatalf("完整的记录应能写进去：%v", err)
	}
}

// 日志里有这个版本不认识的记录（例如更新的版本写的）时，不能自动撤销：撤销时会悄悄跳过它，改动就
// 永远留下了。和中间有损坏的记录一样，交给人工处理。
func TestJournalUnknownOp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	j.close()
	f, _ := os.OpenFile(journalPath(dir), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"op":"from_the_future","name":"x"}` + "\n")
	f.Close()
	if _, err := readJournal(dir); !errors.Is(err, ErrJournalNewer) {
		t.Fatalf("不认识的记录多半是更新的版本写的，不能自动撤销：%v", err)
	}
	// 迁入开头补救时说明用最新的版本运行（它认得这些记录，会接着处理），而不是让人手动处理、删掉回滚资料。
	var out bytes.Buffer
	s := ui.New(&out, false, nil)
	r := testRun(t, Deps{Screen: s}, Options{})
	r.rbDir = dir
	if err := r.recoverInterrupted(context.Background()); !errors.Is(err, ErrJournalNewer) {
		t.Errorf("应提示用最新版本运行：%v", err)
	}
}

// 以前的版本把原地换内容也记成 bind（靠备份目录在 Path 里面区分），把只提交了一部分也记成 commit（靠
// Names 不为空区分）。读日志时换成现在各自单独的记录；这是读旧日志唯一要处理的地方。整个替换的 bind、
// 全部提交的 commit 原样不动。
func TestReadJournalUpgradesOldRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rb")
	os.MkdirAll(dir, 0o700)
	lines := []string{
		`{"op":"start","pid":1}`,
		`{"op":"bind","path":"/srv/data","existed":true,"backup":"/srv/data/.dockhop-old-1","names":["a"],"meta":{"mode":493,"uid":0,"gid":0,"mtime":1}}`,
		`{"op":"bind","path":"/srv/web","existed":true,"backup":"/srv/.web.dockhop-old-1"}`,
		`{"op":"commit","names":["2"]}`,
		`{"op":"commit"}`,
	}
	os.WriteFile(journalPath(dir), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	entries, err := readJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, e := range entries {
		ops = append(ops, string(e.Op))
	}
	if got := strings.Join(ops, " "); got != "start contents bind partial_commit commit" {
		t.Fatalf("读出来的记录：%s", got)
	}
	if c := entries[1]; c.Path != "/srv/data" || c.Backup != "/srv/data/.dockhop-old-1" || !slices.Equal(c.Names, []string{"a"}) || c.Meta == nil {
		t.Errorf("原地换内容的记录读错了：%+v", c)
	}
	if p := entries[3]; !slices.Equal(p.Names, []string{"2"}) {
		t.Errorf("保留下来的组读错了：%+v", p)
	}
}

// v1.2.5 原地换内容时没把目录本身原来的属性记进日志，而是把备份目录建成和它一样的属主和权限，回滚时
// 从备份目录取回。用现在的版本恢复这样的日志时，同样从备份目录取回，不然目录会保持迁移过来的属主和
// 权限（可能是另一个属主，或者更宽的权限）。备份目录不在时（还没开始挪原来的东西），目录还是原来的。
func TestReadJournalUpgradeTakesMetaFromBackup(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "data")
	backup := filepath.Join(dst, ".dockhop-old-1")
	os.MkdirAll(backup, 0o700)
	os.Chmod(backup, 0o751)
	dir := filepath.Join(root, "rb")
	os.MkdirAll(dir, 0o700)
	line := func(b string) string {
		return `{"op":"bind","path":` + strconv.Quote(dst) + `,"existed":true,"backup":` + strconv.Quote(b) + `,"names":["a"]}`
	}
	os.WriteFile(journalPath(dir), []byte(`{"op":"start","pid":1}`+"\n"+line(backup)+"\n"+line(filepath.Join(dst, ".dockhop-old-gone"))+"\n"), 0o600)
	entries, err := readJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := entries[1].Meta; m == nil || m.Mode.Perm() != 0o751 || m.UID != os.Getuid() {
		t.Errorf("应从备份目录取回目录原来的属性：%+v", m)
	}
	if m := entries[2].Meta; m != nil {
		t.Errorf("备份目录不在时没有可取的：%+v", m)
	}
}

// v1.3.0 及以前原地换内容时不迁移扩展属性，日志里没记目录本身的（没有 xattrs 这一项）：那时也没动过它们，
// 读日志时取目录现在的，回滚时才不会删掉。现在写的记录里有这一项（没有扩展属性时是空的），原样不动。
func TestReadJournalUpgradeKeepsDirXattrs(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "data")
	os.MkdirAll(dst, 0o755)
	if err := unix.Lsetxattr(dst, "user.orig", []byte("o"), 0); err != nil {
		t.Skipf("文件系统不支持扩展属性：%v", err)
	}
	dir := filepath.Join(t.TempDir(), "rb")
	os.MkdirAll(dir, 0o700)
	line := func(meta string) string {
		return `{"op":"contents","path":` + strconv.Quote(dst) + `,"backup":` + strconv.Quote(filepath.Join(dst, ".dockhop-old-1")) +
			`,"names":["a"],"meta":` + meta + `}`
	}
	lines := []string{`{"op":"start","pid":1}`, line(`{"mode":493,"uid":0,"gid":0,"mtime":1}`), line(`{"mode":493,"uid":0,"gid":0,"mtime":1,"xattrs":{}}`)}
	os.WriteFile(journalPath(dir), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	entries, err := readJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := entries[1].Meta.Xattrs; len(got) != 1 || string(got["user.orig"]) != "o" {
		t.Errorf("旧日志应取目录现在的扩展属性：%q", got)
	}
	if got := entries[2].Meta.Xattrs; got == nil || len(got) != 0 {
		t.Errorf("现在写的记录原样不动：%q", got)
	}
}

// 上次迁入已经提交，回滚资料却没删干净（这里是改名备份的旧容器删不掉）：这次迁入照常进行，但那份记录不能丢。
// 以前开始这次迁入时（begin）连日志一起删掉，剩下的备份就再也没人管了。下次迁入要接着删，删干净了才删记录。
func TestCommittedLeftoversKeepRecord(t *testing.T) {
	home := t.TempDir()
	j, err := openJournal(filepath.Join(home, "rollback", "current"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Entry{{Op: opRename, Name: "web", ID: "old-web", Backup: "web.dockhop-backup-1"}, {Op: opCommit}} {
		if err := j.add(e); err != nil {
			t.Fatal(err)
		}
	}
	j.close()
	removable, deletes := false, 0
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete || r.URL.Path != "/containers/old-web" {
			return false
		}
		deletes++
		if !removable {
			http.Error(w, `{"message":"删不掉"}`, http.StatusInternalServerError)
			return true
		}
		w.WriteHeader(http.StatusNoContent)
		return true
	})
	dc := fake.Client()
	r := testRun(t, Deps{Docker: dc, Home: home}, Options{})
	if err := r.recoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	mg, err := r.begin(nil, &checked{}, &bundleFiles{}, &scope{})
	if err != nil {
		t.Fatal(err)
	}
	mg.j.close()
	if parked, _ := filepath.Glob(filepath.Join(home, "rollback", "leftover-*")); len(parked) != 1 {
		t.Fatalf("删不掉时记录应挪到一边留着：%v", parked)
	}

	removable = true
	r = testRun(t, Deps{Docker: dc, Home: home}, Options{})
	if err := r.recoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deletes != 2 {
		t.Errorf("下一次迁入应接着删改名备份的旧容器：删了 %d 次", deletes)
	}
	if left, _ := filepath.Glob(filepath.Join(home, "rollback", "*")); len(left) > 0 {
		t.Errorf("删干净了，记录也应删掉：%v", left)
	}
}
