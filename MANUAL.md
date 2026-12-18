# sqlcli — User Manual

sqlcli is a terminal SQL client for Oracle databases. It has a split-screen
interface (connections, SQL editor, results), an editor with **JOE**
(Joe's Own Editor) keybindings, a TOML configuration file, and a searchable
history of every executed statement stored in SQLite.

---

## Contents

1. [Requirements](#1-requirements)
2. [Building](#2-building)
3. [Starting sqlcli](#3-starting-sqlcli)
4. [The screen](#4-the-screen)
5. [Connections](#5-connections)
6. [The SQL editor (JOE keys)](#6-the-sql-editor-joe-keys)
7. [Running SQL](#7-running-sql)
8. [Transactions](#8-transactions)
9. [Results](#9-results)
10. [SQL history](#10-sql-history)
11. [Configuration file](#11-configuration-file)
12. [Files and locations](#12-files-and-locations)
13. [Key reference](#13-key-reference)
14. [Troubleshooting](#14-troubleshooting)
15. [Development and tests](#15-development-and-tests)

---

## 1. Requirements

| Requirement | Notes |
|---|---|
| Go 1.26+ | to build |
| C compiler (gcc) | godror uses cgo |
| Oracle Instant Client | any recent version (tested with 23.26); the database can be 11.2 or newer (tested with 19c) |
| `ORACLE_HOME` | must point at the Instant Client directory, e.g. `/usr/local/oracle` |
| `TNS_ADMIN` | optional; directory containing `tnsnames.ora` if you use TNS aliases |

sqlcli loads the Oracle client library from `ORACLE_HOME` (or from
`oracle.lib_dir` in the config file), so `LD_LIBRARY_PATH` does **not** need
to be set.

## 2. Building

```sh
cd sqlcli
make build          # same as: go build -o sqlcli ./cmd/sqlcli
```

The result is a single binary, `./sqlcli`. Copy it anywhere on your `PATH`.

**Windows.** `make build-windows` builds `sqlcli.exe` (64-bit) on Linux. godror
needs cgo, so this needs the mingw-w64 C compiler (Debian/Ubuntu:
`apt install gcc-mingw-w64-x86-64`), or another one given as `WINDOWS_CC`,
e.g. `make build-windows WINDOWS_CC="zig cc -target x86_64-windows-gnu"`.
On Windows, sqlcli.exe needs the Oracle Instant Client for Windows: set
`ORACLE_HOME` (or `oracle.lib_dir`) to its directory, the one with `oci.dll`.
Use Windows Terminal for the full-screen interface. The configuration is
`%APPDATA%\sqlcli\config.toml`, the history `%LOCALAPPDATA%\sqlcli\history.db`.

## 3. Starting sqlcli

```sh
sqlcli                      # start; choose a connection in the left pane
sqlcli -c ora               # connect to the saved connection "ora" at start
sqlcli -config ./my.toml    # use a different configuration file
sqlcli -l                   # list the saved sessions and exit
sqlcli -s "daily reports"   # start with a saved session (all its SQL tabs)
```

| Option | Meaning |
|---|---|
| `-c NAME` | Connect to the saved connection `NAME` (case-insensitive) on startup. sqlcli exits with an error if no such connection exists. |
| `-config PATH` | Configuration file to use. Default: `~/.config/sqlcli/config.toml`. |
| `-l` | List the saved sessions (name, time saved, number of tabs, connections) and exit. |
| `-s NAME` | Start with the saved session `NAME`: its tabs, their SQL and connections (see [Sessions](#sessions-f10)). The connections panel and object tree are shown as usual (`ui.show_connections`). sqlcli exits with an error if no such session exists. Can't be combined with `-c`. |
| `-version` | Print the version (`sqlcli 0.2`) and exit. |

On first start, if the configuration file does not exist, sqlcli creates it
with default settings and an `example` connection.

To quit, press **^K X** (or **Ctrl-C** when no query is running). If a
transaction is open, sqlcli asks for confirmation and then rolls it back.

## 4. The screen

```
╭─ Connections ──╮╭─ SQL · ora ──────────────────────────────────[x]─╮
│● ora           ││ 1 select level n, 'row '||level label           │
│  test (ro)     ││ 2   from dual connect by level <= 25            │
│                ││ 3                                               │
│                │╰─ ✓ 25 rows · 12ms · at 14:02:31 ────────────────╯
│                │╭─ Results  row 1/25  col 1/2 ────────────────────╮
│                ││   │ N │ LABEL                                   │
│                ││───┼───┼────────                                 │
│                ││ 1 │ 1 │ row 1                                   │
│                ││ 2 │ 2 │ row 2                                   │
╰────────────────╯╰─────────────────────────────────────────────────╯
 ora  TX  │ Ln 2, Col 7 │ 25 row(s) selected.
 F1 help  F2 conns  F3 results  F4 sql  F5 run  F6 history  F7 run all  F8 rollback  F9 commit  F10 sessions …   sqlcli 0.2
```

* **Tab bar** (top, only with two or more tabs): one entry per SQL tab,
  showing its connection, `TX` for an open transaction and `…` while a
  statement runs. When the tabs are wider than the screen the bar scrolls:
  the active tab is always in view, and `◀` / `▶` mark hidden tabs (click
  them, or use the mouse wheel over the bar). See [Tabs](#tabs-several-sql-panels-and-connections).
* **Connections** (left, top): saved connections. `●` marks the active tab's
  connection, `○` one open in another tab, `(ro)` a read-only connection. **F2** hides or shows this panel; when
  hidden, the editor and results use the full width. Below the connections
  is the **object tree** of the current schema (see [Object tree](#object-tree)).
* **SQL** (top right): the editor. The title names the active connection
  (`SQL · ora`), adding `(read-only)` for read-only connections, or says
  `not connected`. It shows `^K-` while a ^K command is waiting for its
  second key. The **bottom border** shows how the tab's last statement went:

  | Footer | Meaning |
  |---|---|
  | `● running 3.2s` | still running (the timer counts up); also `● fetching 12000 rows`, `● exporting` |
  | `✓ 25 rows · 12ms · at 14:02:31` | query finished; the row count follows later fetches (`1000+ rows` → `2500 rows`) |
  | `✓ 3 row(s) updated`, `✓ PL/SQL OK`, `✓ 4 statements, last: 25 rows` | DML, PL/SQL, script (F7) |
  | `✗ ORA-00942: table or view does not exist · 8ms` | failed |
  | `✗ timed out after 30s (query.timeout_seconds)` | stopped by the timeout setting |
  | `■ cancelled after 2.1s` | cancelled with Ctrl-C |

  Each tab keeps its own footer.
* **Results** (bottom right): query results, messages and errors. The title
  shows the selected row and the first visible column.
* **Status bar**: active connection, a **TX** marker when a transaction is
  open, the cursor position, and the last message (red for errors). Running
  times are shown in the SQL panel's bottom border, not here.
* **Bottom line**: the keys of the focused panel (connections, object tree,
  results; the general keys in the editor), or the input line when sqlcli asks
  you something (file name, search text, confirmation, ...).

The focused pane has a blue border. Switch panes with:

| Key | Pane |
|---|---|
| F2 | show the connections panel (focused) / hide it |
| F3 | show the results panel (focused) / hide it |
| F4 | show the SQL panel (focused) / hide it |
| F12 | object tree (shows the left panel if hidden) |
| Ctrl-← / → / ↑ / ↓ | the panel to the left / right / above / below: connections and object tree on the left, SQL editor and results on the right (a hidden panel is shown). Ctrl-→ from the connections or the object tree goes to the SQL editor; Ctrl-← from the SQL editor or the results goes to the object tree |
| Tab / Shift-Tab | next / previous panel, in the order connections → object tree → results → SQL editor; hidden panels are skipped (in the editor, Tab indents) |
| Esc (in Connections/Results/tree) | back to the editor |

You can also click a pane to focus it (see [Mouse](#mouse)).

The SQL and results panels are never hidden together: hiding one while the
other is hidden brings the other back (so F4 with the results hidden switches
to "results only"). Going back to the editor (Esc in the results, connecting,
inserting from history) shows a hidden SQL panel again.

### Mouse

With `ui.mouse = true` (the default):

| Click | Action |
|---|---|
| a pane | focus it |
| in the SQL editor | move the cursor there |
| a row in the results grid | select it; **double-click** opens it in the record view |
| a connection | select it; **double-click** connects the current tab |
| a tab in the tab bar | switch to that tab |
| ◀ / ▶ in the tab bar, mouse wheel over it | scroll the tab bar when the tabs don't fit the screen width |
| `[x]` on the SQL panel's top border | close the tab (on the last tab sqlcli asks before quitting) |
| mouse wheel | scroll the pane under the pointer |

**Copying with the mouse.** Drag with the left button to select, and the
selection is copied to the clipboard when you release the button (the status
bar says what was copied):

* **SQL editor:** the dragged text is marked as a block and copied. Like any
  block, F5 then runs just that selection. A plain click clears a selection
  made by dragging (a block marked with ^K B / ^K K stays until ^K A).
* **Results grid:** the dragged rows are copied as tab-separated values, one
  row per line, NULL as empty, ready to paste into a spreadsheet.
* **DBMS_OUTPUT text:** the dragged lines are copied.

sqlcli copies with the terminal's OSC 52 sequence, which most terminals and
tmux support (also over SSH), and with the system clipboard through the
`github.com/atotto/clipboard` library (on Linux it needs `xclip`, `xsel` or
`wl-copy` installed; macOS works natively). On Windows sqlcli copies only
with OSC 52, which Windows Terminal supports (the old console window
doesn't). Hold Shift while dragging for the terminal's own selection.

## 5. Connections

Press **F2** to show the connections panel; it opens focused. F2 again
hides it. When the panel is already visible, click it to focus it, or press
F2 twice.

| Key | Action |
|---|---|
| ↑ / ↓ (also ^P / ^N, k / j) | select |
| Enter | connect to the selected connection |
| a | add a new connection |
| e | edit the selected connection ([Editing](#editing-and-viewing-a-connection)) |
| v | view the selected connection's settings |
| d | delete the selected connection (asks for confirmation) |
| Esc / Tab | back to the editor |

Adding (**a**) asks, on the bottom line, for:

1. **Connection name**: any label, used with `-c`.
2. **User**: the database user.
3. **Connect string**: one of
   * a TNS alias from `tnsnames.ora`, e.g. `net.ora.sk`
   * Easy Connect, e.g. `dbhost:1521/ORCLPDB1`
   * a full descriptor, e.g. `(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=dbhost)(PORT=1521))(CONNECT_DATA=(SERVICE_NAME=orcl)))`
4. **Password**: typed as `*`. Leave it empty to read the password from an
   environment variable instead, and then enter the variable name
   (default `SQLCLI_PASSWORD`).
5. **Read-only?**: `yes` refuses DML and DDL on this connection
   (`read_only`). Pre-filled with `no`.
6. **Connect as SYSDBA?**: `yes` connects with the SYSDBA role (`sysdba`).
   Pre-filled with `no`.

Added and deleted connections are saved to the configuration file at once.
Press Esc at any question to cancel. A name another connection already uses
is refused.

### Editing and viewing a connection

**e** edits the selected connection. sqlcli asks, on the bottom line, for:

1. **Connection name**, **user** and **connect string**: each pre-filled with
   the current value; press Enter to keep it.
2. **New password**: hidden as you type. Leave it empty to keep the current
   password setting. A typed password is stored in the config file and
   replaces a `password_env` setting.
3. **Password env var** (only when you left the password empty): pre-filled
   with the current variable; clear it for none.
4. **Read-only?** and **Connect as SYSDBA?**: `yes` or `no`, pre-filled.

Nothing is saved until the last answer; Esc at any question cancels without
changes. A name another connection already uses is refused. Tabs that are
connected keep their old settings until you reconnect them (Enter).

**v** shows the selected connection's settings: name, user, connect string
(and whether it is a TNS alias, Easy Connect string or descriptor), where
the password comes from (never the password itself), read-only, SYSDBA,
which tabs have it open, and the config file. Any key closes it.

Switching connections is refused while a transaction is open: roll back (F8)
or commit (F9) first. Read-only connections (`read_only = true`, set in the
config file) allow only `SELECT`, `WITH`, `EXPLAIN` and `DESC`.

**Passwords**: a password typed in the wizard is stored in plain text in the
configuration file. sqlcli writes that file with mode `0600`, readable only by
you. Using `password_env` keeps passwords out of the file entirely.

### Tabs: several SQL panels and connections

Each tab is a separate SQL panel with its own editor, results, status and
**its own Oracle session**. Tabs can use the same connection or different
ones, all at the same time.

| Key | Action |
|---|---|
| ^K O | open a new tab on the same connection as the current tab |
| ^K N / ^K P | next / previous tab |
| Ctrl-PgDn / Ctrl-PgUp | next / previous tab (works in every pane) |
| Alt-1 … Alt-9 | go to tab 1 … 9 |
| ^K Q | close the tab (on the last tab: quit) |
| select in the connections panel, Enter | connect the current tab to another connection |

```
 1 ora TX  │ 2 ora …  │ 3 report
╭─ Connections ──╮╭─ SQL 2 · ora ───────────────────╮
│● ora           ││ select count(*) from big_table  │
│○ report        ││                                 │
```

* Separate sessions mean separate transactions: a change made in tab 1 is
  invisible in tab 2 until you commit it, and F8 / F9 only affect the
  current tab.
* A long statement in one tab doesn't block the others. Switch to another
  tab and keep working; the result appears in its own tab when it finishes.
* Ctrl-C cancels the statement in the current tab only.
* Closing a tab with an open transaction asks first and rolls it back.
  Quitting lists every open transaction and running statement before it
  asks.

### Object tree

The bottom of the connections panel shows the objects of the current tab's
schema, grouped: Tables, Views, Materialized views, Packages, Procedures,
Functions, Types, Sequences, Synonyms, Triggers, Indexes, Java sources, Java
classes, Java resources and Database links (with counts), then every other
object type of the schema (Jobs, Queues, Libraries …). Package and type
bodies are part of their package or type; LOBs and partitions are not shown.
Tables and views open to their columns with types (`ID  NUMBER(5) NOT
NULL`), packages to their functions and procedures. Invalid objects are
marked `✗`. The tree loads when a tab connects, follows the active tab's
connection, and is loaded again after `CREATE`, `DROP`, `ALTER` or `RENAME`
(and after compiling with c), keeping open groups and objects and the selection.

| Key | Action |
|---|---|
| Tab (in the connections list) | go to the tree; Tab again goes to the results, Shift-Tab back |
| ↑ / ↓, PgUp / PgDn, Home / End | move |
| Enter / → | open a group or object (Enter on a leaf inserts its name) |
| ← | close, or go to the parent |
| i | insert the name at the editor cursor (`package.member` for members) |
| d | `DESC` the object |
| s | open a **new SQL tab** with `select * from` the table, view or synonym and run it at once |
| e | open a **new SQL tab** to edit the table's rows: `select rowid, col1, col2, … from table`, run at once; the result can be edited with u, i and d |
| / or f | **filter** the objects by name (see below) |
| I (Shift-i) | **import** a CSV, TSV, XLSX or JSON file into the selected table, or into a table you name — a new one is created (see [Importing](#importing)) |
| F (Shift-f) | **find text in definitions**: asks for a text and searches the source of procedures, functions, packages and package bodies, types, triggers, Java sources and views (case-insensitive). The matching lines show in the results grid — `OBJECT_TYPE`, `OBJECT_NAME`, `LINE`, `TEXT` — and the status line says how many lines in how many objects contain it (at most 5000 lines are shown). **Enter**, Ctrl-D or a double click on a match opens the object's source (DDL) in a new tab with the cursor on that line and the searched word. The **tree is filtered** too: it shows only the objects whose source contains the text (`F "text"` on its last line; together with a name filter if one is set); **x** removes it |
| x | remove the filters — the name filter and the F search (the selected object stays selected) |
| C (Shift-c) | collapse the whole tree (groups and objects); the selection moves to its group |
| r | reload the tree |
| Ctrl-D | open the object's **DDL** in a new SQL tab (see below) |
| c | **compile** the object: `ALTER … COMPILE` for packages (spec and body), types, procedures, functions, triggers, views, materialized views, synonyms and Java sources (`ALTER JAVA CLASS … RESOLVE` for classes). The results pane says whether it compiled cleanly and lists the compilation errors (`LINE/COL message`, per spec and body); the tree is reloaded so `✗` marks follow. Compiling is DDL, so with an open transaction sqlcli asks first (it would be committed) |
| Esc | back to the editor |

A click selects, a double-click opens, the mouse wheel scrolls. Names too
long for the tree are cut with `…`; while the tree has focus, the status line
shows the selected object's full name and type in place of the editor's
line and column (`TABLE.COLUMN  type` for a column, `PACKAGE.MEMBER
function` for a member).

**Filter.** / (or f) asks on the bottom line for a filter and the tree
follows as you type: only objects whose name contains the text are shown
(case-insensitive; `*` or `%` match any text, e.g. `emp*hist`), groups
without matches are hidden, the others open and show `matching/all` counts,
and the first match is selected. The filter is shown on the last line of the
tree (`/ emp  3 matches`). Enter keeps it, Esc goes back to the previous
filter, and an empty filter — or **x** in the tree — shows all objects again. Each connection's tree
keeps its own filter, also when it is reloaded (r).

**Ctrl-D** opens a new SQL tab (with its own session on the same connection)
holding the object's DDL from `DBMS_METADATA.GET_DDL`: for a package its
specification and then its body, for a type its spec and body, for a Java
source `CREATE OR REPLACE AND COMPILE JAVA SOURCE …` with its lines as
stored (from `USER_SOURCE`). Statements end
with `;` or `/`, so the tab can be run as it is (F7). The title shows
`DDL PACKAGE NAME`, and ^K D offers `name.sql` as the file name. On a column
or a package member, Ctrl-D uses its table or package. Reading the DDL
doesn't open a transaction.

## 6. The SQL editor (JOE keys)

The editor uses the keybindings of JOE. Arrow keys, Home, End, PgUp, PgDn,
Delete and Backspace work as usual. Text you type is inserted at the cursor.
Pasting from the terminal (bracketed paste) inserts the whole text at once.

**Pasted text is cleaned.** Text copied from Teams, Outlook, Word or web
pages can contain characters you can't see but Oracle compares, so
`where name = '…'` with a pasted value would never match: NUL bytes (text
in UTF-16 arrives as a 0 byte before every letter), other control
characters, zero-width spaces and joiners, byte order marks, soft hyphens
and direction marks. sqlcli removes them from everything you paste or type —
in the editor, the CLOB text panel and the questions on the bottom line —
turns non-breaking spaces into plain spaces and Windows line ends into plain
ones, and says in the status line how many characters it removed.

### Moving

| Key | Action |
|---|---|
| ^B / ^F | character left / right |
| ^P / ^N | line up / down |
| ^Z / ^X | word left / right (also Alt-← / Alt-→; Ctrl-arrows move between panels) |
| ^A / ^E | beginning / end of line |
| Home | first non-blank character; press again for column 1 |
| ^U / ^V | page up / down |
| ^K U / ^K V | top / end of buffer (also Ctrl-Home / Ctrl-End) |
| ^K L | go to line (asks for the number) |

### Deleting

| Key | Action |
|---|---|
| ^D | delete character under cursor |
| Backspace | delete character left of cursor |
| ^Y | delete the whole line |
| ^W | delete word to the right |
| ^O | delete word to the left |
| ^J | delete to end of line |

### Undo

| Key | Action |
|---|---|
| ^_ | undo (typed text is undone one word at a time) |
| ^^ | redo |

Terminals send these keys differently. sqlcli also accepts Ctrl-/ and Ctrl-7
for undo, and Ctrl-6 for redo.

### Blocks

A block is the text between two marks. Set the marks, then act on the block.
The block is highlighted.

| Key | Action |
|---|---|
| ^K B | mark block begin at the cursor |
| ^K K | mark block end at the cursor |
| ^K C | copy the block to the cursor |
| ^K M | move the block to the cursor |
| ^K Y | delete the block |
| ^K W | write the block to a file |
| ^K A | clear the block marks (sqlcli-specific) |

**Between tabs:** as in JOE, there is one block across all SQL panels. In a
tab without a block of its own, ^K C copies (and ^K M moves) the most recently
marked block of another tab to the cursor; the copy becomes the marked block,
so it can be copied on again. Within one tab ^K C / ^K M work as before.

When a block is marked, **F5 runs the block** instead of the statement under
the cursor (see [Running SQL](#7-running-sql)). Clear it with ^K A to return
to running single statements.

### Search and files

| Key | Action |
|---|---|
| ^K F | find (case-insensitive, wraps at end of buffer); asks for options: **r** replace, **c** match case, **a** replace all without asking |
| ^L | find next |
| ^R | search and replace |
| ^K D | save the SQL panel to a file (see below) |
| ^K I | load a file into the SQL panel, replacing its text (see below) |
| ^K R | insert a file at the cursor |

**Search and replace.** ^R asks for the text to find and its replacement;
^K F does the same when you answer the options question with **r** (add
**c** to match case, or **a** to replace every match without asking). The
search starts at the cursor, wraps at the end of the buffer and stops where
it started. Each match is highlighted and the bottom line asks: **y** (or
Space) replaces it, **n** skips it, **a** replaces it and all the rest,
**Esc** stops. The status line says how many were replaced; one ^_ undoes the
whole replace.

File names may start with `~/`. **Tab completes file names** in these
questions (and when saving, loading or exporting): a single match is completed
fully (directories get a `/`, so the next Tab looks inside), several matches
are completed as far as they agree and listed in the status line, and Tab
again steps through them. Hidden files are offered when the name starts
with `.`.

**Saving the SQL panel (^K D)** asks for the file name, offering the tab's
last file (or `query.sql` the first time). Saving again to the same file
doesn't ask; another existing file is replaced only after you confirm. The
file name is then shown in the SQL panel's title (`SQL · ora · report.sql`).
^K D also works from the connections and results panes.

**Loading a file (^K I)** replaces the SQL panel's text with a text file,
puts the cursor at the top-left corner, and makes it the tab's file: the title
shows its name and ^K D saves back to it. ^_ (undo) brings back the previous
text. Directories, binary files and files over 10 MB are refused. To insert a
file at the cursor instead, use ^K R.

### Other

| Key | Action |
|---|---|
| Enter | new line, keeping the indentation (`editor.auto_indent`) |
| Tab | insert spaces to the next tab stop (`editor.tab_width`) |
| ^K H or F1 | help screen |
| ^K X | quit sqlcli |
| ^K O / ^K N / ^K P / ^K Q | new / next / previous / close tab ([Tabs](#tabs-several-sql-panels-and-connections)) |
| Ctrl-C after ^K | cancel the pending ^K command |

^K commands also accept the Ctrl form of the second key, as JOE does:
^K ^B works like ^K B.

The window commands ^K X (quit), ^K Q (close tab), ^K O (new tab),
^K N / ^K P (next / previous tab), ^K E (sessions) and ^K H (help) also work in the
connections and results panes. The status bar shows `^K-` while sqlcli waits
for the second key.

### Code completion

With `editor.completion = true` (the default) the editor suggests what to
type next:

* The list **opens by itself** once you have typed two letters of a word and
  something matches, and right after a `.` (`e.` for an alias). **Ctrl-Space**
  opens it at any time, also on an empty position.
* It offers the columns of the tables in the current statement first, then
  tables, views and synonyms of your schema, then other objects (sequences,
  packages, procedures …), SQL keywords, functions, data types and public
  synonyms (`DUAL`, `DBMS_OUTPUT` …).
* After `alias.` or `table.` it lists only that table's columns. Aliases are
  read from the statement's `FROM` and `JOIN` clauses (`from employees e`,
  `join hr.jobs as j`).
* After `package.` it lists the package's **functions and procedures**
  (`testpkg.` → `CALL1 function`, `CALL2 function`), also for standard
  packages through their public synonyms (`dbms_output.` → `PUT_LINE` …) and
  with an owner (`men.testpkg.`). Overloaded subprograms are listed once.
* Object names are loaded in the background when a tab connects (once per
  connection). Columns are loaded from the data dictionary the first time
  they are needed, following synonyms. After `CREATE`, `DROP`, `ALTER` or
  `RENAME` the names are loaded again.
* The inserted text follows how you type: after `emp` you get `employees`,
  after `EMP` you get `EMPLOYEES`. Names that need quotes (`"MixedCase"`) get
  them.

| Key | Action |
|---|---|
| typing | refines the list |
| ↑ / ↓ (^P / ^N), PgUp / PgDn | choose an entry |
| Tab | insert the chosen entry |
| Enter | insert the chosen entry; if the word is already complete, start a new line as usual |
| Esc | close the list |
| Ctrl-Space | open the list now |

Set `completion = false` (or `"no"`) to turn it off; Tab then indents as usual.

### AI completion

sqlcli can suggest the rest of a line or statement with an AI model. After
a short pause in typing at the end of a line, the suggestion appears in grey
italics after the cursor: **Tab** accepts it (one ^_ undoes it), **Esc** or
any other key drops it. Nothing is ever run by the AI. While you write a
comment (`-- …` or inside `/* … */`, e.g. a Shift-F7 request) no suggestions
are asked for, nor while the SQL panel holds nothing but blanks and
comments (an empty panel never gets any), and a suggestion the model writes as a comment (say on the
line after a `--` line) is cut where the comment starts, or not shown at
all; `in_comments = true` in `[ai]` turns both off.

Each request sends the text around the cursor and a description of the
schema: the names of the tables, views and stored code, and for the tables
the statement uses (or whose name starts with the word being typed) their
columns, types and foreign keys. It is read once per connection and again
after DDL.

Three profiles, chosen with `[ai] use` or at runtime with **`AI gpu`**,
**`AI cpu`**, **`AI claude`** or **`AI off`** in the SQL panel (`AI` alone
shows the current one); the status line shows it (`AI gpu`, with `…` while a
suggestion is on its way) in **green** once the model has answered (a local
model when it is loaded, Claude after the first suggestion) and in **red**
after an error:

| Profile | Runs |
|---|---|
| `gpu` | a local model through [Ollama](https://ollama.com) on the graphics card, e.g. `qwen3-coder:30b`; nothing leaves the machine |
| `cpu` | the same Ollama server with the model kept off the GPU (`num_gpu = 0`): slower, no graphics card needed |
| `claude` | Claude through the Messages API, directly or through a proxy |

Local models complete *between* the text before and after the cursor
(fill-in-the-middle); for Qwen, StarCoder, Codestral and DeepSeek coder
models sqlcli writes the model's own FIM tokens, so it works even when
Ollama's template doesn't declare it. The model is loaded when sqlcli
starts and kept loaded (`keep_alive`), so suggestions take well under a
second on a GPU. `num_ctx` (default 32768 tokens) sets the model's context
window: Ollama's own default is a few thousand tokens and silently cuts the
start of a longer prompt, where the schema is. A larger window needs more
memory (with qwen3-coder:30b about 3 GB for 32768).

**Thinking (local models).** Models that think before answering (qwen4,
gpt-oss, qwen3.6, deepseek-r1 …) get a thinking level from `inline_effort`
(inline completion, default `off`), `fix_effort` and `generate_effort`
(default `medium`) in `[ai.gpu]` / `[ai.cpu]`: `off`, `low`, `medium`,
`high`, `xhigh` or `max`. sqlcli asks Ollama which levels the model has and
sends the highest one not above the setting (qwen4 has off, low, high and
xhigh, so `medium` is sent as `low`; gpt-oss can't stop thinking, so `off`
is sent as `low`; a model with only on/off thinks for anything but `off`).
Models that don't think (qwen3-coder) get nothing. More thinking is slower:
with qwen4 a query took about 2 s with thinking off, 7 s at `low` and 22 s
at `high`. Inline completion with raw fill-in-the-middle prompts never
thinks. The AI status page (Shift-F8) shows what each setting is sent as.

**Claude** reads `ANTHROPIC_API_KEY` and `ANTHROPIC_BASE_URL` from the
environment, or else from the `env` block of Claude Code's settings file
(`ai.claude.settings`, by default `~/.claude/settings.json`), so the key
needs no copy in sqlcli's config. `base_url` overrides the address (a proxy
such as `https://keystone.example/v1`); `auth_header = "x-api-key"` sends the
key in that header instead of `Authorization: Bearer` for proxies that want
it. Refusal fallbacks are on (a refused request is answered by a fallback
model in the same call); if the proxy rejects them sqlcli continues without.

**Fixing errors (Shift-F6).** After a statement fails — an Oracle error, or
a PL/SQL unit created with compilation errors — the status line adds
`Shift-F6: fix with AI`. Shift-F6 sends the statement, the error and the
schema description to the AI profile in use; its answer opens in a preview
with the error, the reason (`Why: …`) and the change as a line diff (`-`
removed in red, `+` added in green). **Enter** replaces the statement in the
editor (one ^_ undoes it), **r** replaces it and runs it, **c** copies the
fix, **Esc** leaves the editor as it is. If the statement isn't in the
editor any more (edited, or `&variables` were substituted), the fix is
inserted at the cursor. Claude answers at `fix_effort` (default `medium`).
The key can be changed (`ai_fix` in `[keys]`).

**Writing SQL (Shift-F7).** Write what you need as a comment —
`-- the 5 customers with the highest total of their orders` (several `--`
lines in a row count as one request, and so does a `/* … */` comment on
lines of its own, on one line or several) — and press Shift-F7 on it; elsewhere
Shift-F7 asks for the request on the bottom line. The AI gets the request,
the SQL panel's text for context, and the schema: all object names, plus
the columns (with their comments) and foreign keys of tables. When the
schema has no more tables and views than `max_tables`, all of them are
described. Otherwise sqlcli picks the tables the panel already uses, then
the tables that match the request's words in their names, column names or
comments — parts of names match by prefix, so "interfaces" finds
`DEVICE_INT` and "speed" finds a table with `IN_SPEED`; the tables covering
words not yet covered come first — then the tables joined to them by
foreign keys, so it can write the joins. (How the description is split
and cached: see Schema caching below.) Oracle then **parses** each generated query or DML
statement (`DBMS_SQL.PARSE`: names, types and privileges are checked,
nothing runs). The preview shows the SQL and `✓ Oracle parsed it` or
`✗ Oracle rejected it: ORA-…`. **Enter** inserts it into the SQL panel the
request came from — if you moved to another tab meanwhile, that tab becomes
active again — on the line right below the request comment (found again if
lines were added or removed meanwhile; at the cursor for a typed request;
one ^_ undoes it). A tag line goes above the SQL: `generated_comment` in
`[ai]` (default `"-- generated by AI ({model}, {date})"`; `{model}`,
`{profile}` and `{date}` are filled in; `""` = no tag). The tag line isn't
part of the request when Shift-F7 is pressed on the comment again. **r** inserts and runs
it, **c** copies it, **f** (after a rejection) inserts it and asks the AI
to fix it with Oracle's error (the Shift-F6 preview), **Esc** drops it. The
key can be changed (`ai_generate` in `[keys]`). Claude writes the SQL at
`generate_effort` (default `medium`; `high`, `xhigh` or `max` think longer
over harder queries, which takes longer and costs more; `low` is quickest).
A local model that thinks gets its own `generate_effort` from `[ai.gpu]` /
`[ai.cpu]` (see Thinking above). sqlcli waits for the SQL at most
`generate_timeout_seconds` (in `[ai]`, default 300; 0 = no limit), then
says so in the status line; a slow model with much thinking may need more.
The AI status page (Shift-F8) stops a request sooner.

**AI status (Shift-F8).** The page shows the profile in use (model,
address, context window or efforts, one per line), whether the AI answers,
the inline settings, whether the schema is sent (and which setting decides
it), `max_tables`, the schema read for the current connection, the last
request that sent a schema, the **tokens** used since sqlcli started (per
profile: input, output, number of requests; for Claude also how much input
was read from or written to the prompt cache), and the log file. Below are the requests
**waiting for an answer**, with their kind (`inline`, `fix`, `generate`,
`warm` = loading the model), time running and what they are about, and the
**recent** ones with their time, tokens (input → output) and result.
Token counts are what the provider reports: Ollama's prompt and answer
tokens, or Claude's `usage`, where the output includes Claude's thinking.
**e** opens `AI skills` (the AI_SKILL rows, or the script that creates the table), **↑↓** choose a request,
**Enter** shows exactly what was sent — the instructions, the schema, the
text before and after the cursor or the question — and the answer (Esc goes
back), **s** stops waiting for a running one (a slow fix or SQL request, or
a model that takes long to load), **S** stops all, **r** rereads the
schema of the connection with the next request, **Esc** closes. `AI status`
in the SQL panel opens it too. While a fix or SQL request is on its way,
the status line names the key. The key can be changed (`ai_status` in
`[keys]`).

**AI log.** With `log_file` in `[ai]` (e.g. `"~/.local/state/sqlcli/ai.log"`)
everything sent to the AI is appended to that file (created with mode 600):
for each request its number, time, profile and kind, the schema
description (written once while it doesn't change: `schema: the same as
#12`), the text before and after the cursor or the instructions and the
question, then the answer with the time it took and its tokens, the error,
or `stopped`.
The log can grow quickly with inline suggestions on; empty (the default)
writes nothing.

**AI skills (the AI_SKILL table).** Notes that the schema can't give the
AI — what the tables are for, how to join tables without a foreign key,
units ("IN_SPEED is bits per second"), what words mean ("an interface is a
row of DEVICE_INT"), example queries — go into an `AI_SKILL` table in the
connection's schema (a synonym to a shared one works too). Each connection
therefore has its own. `AI skills` in the SQL panel opens a new tab with
its rows (editable: **u** or **Enter** on a value, the content opens in the
text panel, **i** adds a row, F9 commits); without the table it opens the
`CREATE TABLE` script instead, with an example row — F7 runs it. Columns:

| Column | Meaning |
|---|---|
| `name` | a title, sent as `## name` above the text |
| `applies_to` | `ALL` (every request), `SQL` (Shift-F7), `FIX` (Shift-F6) or `INLINE` |
| `enabled` | `Y` / `N` |
| `sort_order` | order of the notes (then by name) |
| `content` | the text (CLOB) |

`ALL` notes are sent right after the schema, in the cached part, so with
Claude they cost the cache price after the first request; the notes of one
kind go with that kind's requests only. Up to about 20,000 characters per
kind are sent. They are read with the schema, again after any statement
that names `AI_SKILL` (in that tab's session, so before the commit too) or
a rollback, and with **r** on the AI status page, which also shows how
many there are; **e** there opens `AI skills` (the rows, or the script that
creates the table).
The `AI_SKILL` table itself isn't described to the AI as a table. For
Claude the notes follow the metadata policy below, like the schema.

**Schema caching.** Every request on a connection — inline completion, a
fix, a SQL request — starts with the same schema text: the connection's
description, built once (sorted; read again after DDL or with `r` on the
AI status page). With at most `max_tables` tables and views it describes
them all; with more, the `max_tables` tables with the most foreign keys,
whatever the request. Tables a request needs beyond that (the ones its
statement uses, or that match its words) are sent after it, with the
request. Because the start is identical:

- **Claude** reads it from its prompt cache, at a small part of the
  normal input price (on Opus 5.5 $0.20 instead of $4 per million tokens).
  Requests at the same effort share one cache entry per connection; a
  different effort needs its own (on Opus 5.5 a change of effort makes the
  cache be written again), so with the default `inline_effort = "low"` and
  `fix_effort` / `generate_effort = "medium"` there are two: one for inline
  completion, one for fixes and SQL.
  The first request writes it (1.25× the normal price). A cache entry lives
  `cache_ttl` after each use (`"5m"`, the default, or `"1h"`, whose write
  costs 2×: worth it if you often pause 5–60 minutes between AI requests).
  The AI status page shows how much input was read from the cache.
- **Ollama** reuses what it has already processed of the prompt: with a
  schema of about 22,000 tokens a fix after a SQL request took 0.1 s of
  prompt processing instead of 12.6 s.

**Metadata policy.** Local profiles always get the schema description. For
Claude it is sent only with `send_metadata = true` (the default); a
connection can opt out with `ai_send_metadata = false`, or switch AI off with
`ai = false`. Table data is never sent.

### Syntax highlighting

With `editor.syntax_highlight = true` (the default) the editor colours SQL and
PL/SQL as you type:

| Colour | What |
|---|---|
| bold blue | keywords (`SELECT`, `FROM`, `BEGIN`, `LOOP` …) |
| cyan | data types (`NUMBER`, `VARCHAR2`, `DATE` …) |
| yellow | built-in functions when followed by `(` (`COUNT(`, `TO_CHAR(`, `NVL(` …) |
| green | strings, including `N'…'` and Oracle's `q'[…]'` quoting |
| pink | numbers (`42`, `1.5`, `1e3`) |
| grey italic | comments, `-- …` and `/* … */` |
| orange | bind variables (`:id`, `:1`) |

Comments and strings that span several lines are coloured correctly. Names
after a dot (`t.from`, `pkg.select`) and quoted identifiers (`"SELECT"`) are
not treated as keywords. A marked block is shown in the block colour.

Set `syntax_highlight = false` (or `"no"`) to turn it off. The option also
accepts `"yes"` / `"no"` and `"on"` / `"off"`.

## 7. Running SQL

| Key | Runs |
|---|---|
| **F5** (also Ctrl-Enter / Alt-Enter if your terminal sends them) | the **marked block**, or else the **one statement the cursor is in** |
| **F7** | the **whole buffer** as a script |
| **Shift-F5** | the **execution plan** of the statement F5 would run |
| **Ctrl-C** | cancel the running statement |

Statements run one after another. If one fails, the rest are skipped. The
results pane shows the last query result, or the messages of all statements.

**Explain plan (Shift-F5).** sqlcli runs `EXPLAIN PLAN FOR` the statement under
the cursor (or the one statement of the marked block), then
`SELECT * FROM TABLE(DBMS_XPLAN.DISPLAY('plan_table',null,'all'))`, and shows
the plan as text in the results pane (`── Execution plan ──`), with the plan
hash, the operations, predicates and column projection. The statement itself
doesn't run. **o** switches to the plan rows as a grid and back. PL/SQL
blocks and SQL\*Plus commands can't be explained. The key can be changed
(`explain` in `[keys]`).

### How statements are separated

sqlcli follows SQL\*Plus conventions:

* A plain SQL statement ends with a `;`, at a blank line, or at a line holding
  only `/`. The `;` may be anywhere on a line, so one line can hold several
  statements. A `;` inside a string (`'a;b'`) or a comment does not end a
  statement.
* A **PL/SQL block** ends **only** with a line holding only `/`. PL/SQL blocks
  start with `DECLARE`, `BEGIN`, `CREATE [OR REPLACE] PROCEDURE | FUNCTION
  | PACKAGE | TRIGGER | TYPE`, or `WITH FUNCTION` / `WITH PROCEDURE` (a query
  with inline PL/SQL). This lets them contain blank lines and `;`.
  sqlcli also follows the block structure (`BEGIN … END`, nested
  procedures and functions, `CASE`, `END IF` / `END LOOP`, a package's
  initialisation section), so a unit also ends at its last `END …;` without a
  `/`: a package spec, its body and a `SELECT` using it can follow each other
  directly. A line starting with `CREATE`, `ALTER`, `DROP`, `GRANT` or
  `REVOKE` always starts a new statement. Type specs, external (`LANGUAGE
  JAVA` / `C`) procedures and `WITH FUNCTION` queries still need the `/`.
* A **Java source** (`CREATE [OR REPLACE] [AND COMPILE] JAVA SOURCE …`) ends
  only at a line holding only `/`. Its text is Java: `;`, quotes, `--` and
  `//` inside it are left alone.
* Strings may use Oracle's `q'[…]'` quoting (`[]`, `()`, `{}`, `<>` or any
  other delimiter); `;`, `'` and comment marks inside are just text.

**Creating PL/SQL objects.** After `CREATE` of a procedure, function,
package, package body, trigger or type, sqlcli reports `PACKAGE BODY X
created.`, or, if Oracle found errors, `… created with compilation errors.`
in red with the errors listed in the results pane, like SQL*Plus `SHOW
ERRORS`:

```
── Compilation errors ──
PACKAGE BODY SQLCLI_TEST_PKG created with compilation errors.
  4/5  PLS-00201: identifier 'NO_SUCH_PROC' must be declared
```

`4/5` is the line and column inside the object. An F7 script continues after
an object with errors and lists the errors of every statement.

**Comments** (`-- …` and `/* … */`) before and after a statement are
skipped: they are not sent to Oracle and not saved in the history. A part of
the buffer that holds only comments is not a statement at all, so commented-out
SQL never runs and never breaks an F7 script. Comments inside a statement stay,
including optimizer hints (`/*+ … */`).

**With the cursor inside a comment, F5 runs nothing** (the status bar says
so): anywhere in a `/* … */` block, or anywhere on a line that holds nothing
but comments (also just after a closing `*/`, or on the indentation before
`-- note`). A `--` comment **at the end of a line with code** is different:
with the cursor in it, F5 ignores the comment and runs the statement before
it (`select * from emp; -- all rows`). A marked block runs as usual, wherever
the cursor is.

**F5 runs exactly one statement: the one the cursor is in.** The position just
after a statement's closing `;` still counts as inside it. If the cursor is on
a blank line, the statement above it runs.

The trailing `;` or `/` is removed before the statement is sent to Oracle.
PL/SQL blocks keep their final `;`, which Oracle requires.

Example buffer:

```sql
select * from netlist;
select * from nsm;
select 1 from dual; select 2 from dual;

update emp set sal = sal * 1.1
 where empno = 7369

begin
  dbms_stats.gather_table_stats(user, 'EMP');

  dbms_output.put_line('done');
end;
/
```

* Cursor on line 1, F5: runs only `select * from netlist`.
* Cursor on line 2, F5: runs only `select * from nsm`.
* Line 3: the cursor's position on the line decides which `select` runs.
* Cursor on either line of the `update`, F5: runs the update. It has no `;`;
  the blank line ends it.
* Cursor anywhere in the PL/SQL block, including its blank line, F5: runs the
  block.
* F7: runs all six statements in order.

To run several statements with one key, mark them as a block
(^K B ... ^K K) and press F5, or press F7 for the whole buffer.

### SQL*Plus commands

sqlcli understands the SQL*Plus commands used most, typed in the SQL panel
or in scripts. Each takes one line and is read as written, so quotes and `;`
in it are just text (a trailing `;` is optional). Commands can be shortened
like in SQL*Plus (`DESC`, `SHO ERR`, `PRO`, `DEF`, `SPO`, `STA`).

| Command | What it does |
|---|---|
| `DESC name` | Columns of a table/view/synonym, or functions and procedures of a package / standalone subprogram with arguments, in the results grid (see below) |
| `EXEC proc(args)` | Runs `BEGIN proc(args); END;` |
| `SHOW ERRORS` | Compilation errors of the last object created in this tab's session; `SHOW ERRORS PACKAGE BODY name` for a given one |
| `SHOW USER` | The database user |
| `SET SERVEROUTPUT ON` / `OFF` | Collect DBMS_OUTPUT or not (`ON` is the start value, see `query.dbms_output`) |
| `SET DEFINE ON` / `OFF` | Switch `&` substitution on or off |
| `DEFINE name = value` | Set a substitution variable; `DEFINE name` shows one, `DEFINE` alone lists all |
| `UNDEFINE name …` | Remove variables |
| `ACCEPT name [PROMPT 'text']` | Ask for a value (with your text) and keep it as a variable |
| `PROMPT text` | Print text in the output section |
| `@file [args]`, `START file [args]` | Run a script (`.sql` is added when there's no extension); `args` become `&1`, `&2` … |
| `@@file [args]` | Run a script from the folder of the script that calls it |
| `SPOOL file [APPEND\|REPLACE\|CREATE]` / `SPOOL OFF` | Write what runs to a text file (`.lst` when there's no extension) |
| `REM text` | A comment line |
| `EXIT` / `QUIT` | In a script: end the script (sqlcli keeps running) |
| `SET LINESIZE`, `PAGESIZE`, `ECHO`, `FEEDBACK` …, `COLUMN`, `BREAK`, `TTITLE`, `WHENEVER` … | Accepted without effect, so SQL*Plus scripts run unchanged |

`SET TRANSACTION`, `SET ROLE` and `SET CONSTRAINTS` are SQL and go to Oracle.
`HOST` is not supported.

**DESC** shows, for a table, view or synonym, each column with `NULL?` and
its type as SQL*Plus shows it (`NUMBER(10,2)`, `VARCHAR2(30 CHAR)`,
`NOT NULL`); for a package every function and procedure with its arguments,
types, `IN` / `OUT`, defaults and return type. `owner.name` works and
synonyms are followed (`desc dual`, `desc dbms_output`).

**Substitution variables.** `&name` and `&&name` are replaced by the value
of a `DEFINE`d variable, also inside strings (`where ename = '&who'`); a `.`
right after the name ends it (`&tab._history`). Comments are left alone. A
variable without a value makes sqlcli ask for it before anything runs
(`Enter value for city:`); `&&name` and `ACCEPT` keep the answer for later
statements, `&name` uses it for this run only. Variables belong to the tab.
Substitution is on at start (`query.substitution = true`); text like
`'A&B'` then asks for `B`, so use `SET DEFINE OFF` (or set
`substitution = false`) when your SQL contains `&`.

**Scripts** can call scripts (`@@` relative to the caller), up to 20 deep.
Their statements run one after another like F7, and stop at the first error.

**SPOOL** writes each statement (as `SQL> …`), query results as a text table,
messages, compilation errors and output to the file until `SPOOL OFF` (or
until sqlcli ends). Only rows fetched when the query ran are written
(`query.max_rows`).

## 8. Transactions

By default (`query.auto_commit = false`) changes are **not** committed
automatically:

* `INSERT`, `UPDATE`, `DELETE`, `MERGE`, PL/SQL blocks and `CALL` start a
  transaction if none is open. The status bar shows **TX**.
* **F8** rolls back, **F9** commits. You can also run `COMMIT` or `ROLLBACK`
  as statements.
* DDL (`CREATE`, `ALTER`, `DROP`, `TRUNCATE`, `GRANT`, ...) makes Oracle
  **commit the open transaction** implicitly. sqlcli reports this in the
  message and clears the TX marker.
* Quitting with an open transaction asks for confirmation and rolls it back.
  Switching connections is refused until you commit or roll back.

With `auto_commit = true`, every statement is committed as soon as it
succeeds, and TX never appears.

## 9. Results

Press **F3** to show the results panel; it opens focused. F3 again hides it,
and the SQL panel gets the whole height. When the panel is visible, click it
to focus it, or press F3 twice.

| Key | Action |
|---|---|
| ↑ / ↓ (^P / ^N, k / j) | select row |
| PgUp / PgDn (^U / ^V) | page |
| mouse wheel | scroll three rows (works without focusing the pane) |
| Home (^A, g) | first row |
| End (^E, G) | last row; **fetches all remaining rows first** |
| ← / → (^B / ^F, h / l) | move the cell cursor one column left / right |
| u | edit the current cell ([Editing cells](#editing-cells)) |
| i / d | insert a new row / delete the current row |
| Enter | show the selected row as a record ([Record view](#record-view)) |
| o | switch between the grid and DBMS_OUTPUT (when a query produced both) |
| e | export the result to a .csv, .tsv, .json, .xlsx, .xls or .sql (INSERT statements) file ([Exporting](#exporting)) |
| c | copy the cell under the cell cursor to the clipboard (the value as it is; NULL copies as empty) |
| C | copy the current row: one `COLUMN: value` line per column |
| Shift-↑ ↓ ← →, Shift-PgUp / PgDn / Home / End | **select rows** (Shift-↑↓: whole rows) **or a block of cells** (Shift-←→); c then copies it, C copies it with the column names (see below) |
| Esc / Tab | back to the editor |

**Selecting several rows and cells.** **Shift-↑ / Shift-↓** (and Shift-PgUp
/ PgDn / Home / End) select **whole rows**, from the row where you started to
the cursor; the footer shows `3 row(s) selected`. **Shift-← / Shift-→** select
a rectangular block of cells instead: started on their own, from the current
cell; after Shift-↑↓, they narrow the selected rows to the columns from the
one you started on to the cell cursor (`3×2 selected`). The selection is
highlighted. **c** copies
the block as tab-separated text — one line per row, NULL as empty, values
with tabs, line breaks or quotes in double quotes — so it pastes into a
spreadsheet; **C** adds a first line with the column names. Esc or any other
key clears the selection.

**Without Shift.** Some terminals keep Shift-↑ / Shift-↓ for themselves
(scrolling their scrollback, e.g. Konsole, Terminator, Tilix), so sqlcli never
sees them. Then use the **selection mode**: **v** or **Space** starts
selecting whole rows at the cursor, the plain cursor keys extend the
selection (← / → narrow it to columns), c / C copy, and v, Space or Esc end
it. To see which keys reach sqlcli, start it with `SQLCLI_DEBUG_KEYS=1`: the
status line then shows the name of each key (`key: "shift+down"`).

### Editing cells

The grid has a **cell cursor**: ← / → move it between columns (the grid
scrolls sideways to keep the column visible), ↑ / ↓ between rows. **u** edits
the current cell: the bottom line asks for the new value, filled in with the
current one; an empty value sets NULL (for text that's the same in Oracle).
sqlcli then runs

```sql
UPDATE table SET column = :value WHERE ROWID = :rowid
```

with bind variables, in the tab's transaction like any DML: **F9 commits, F8
rolls back**, and after a rollback the edited cells show their old values
again (with `query.auto_commit = true` each change is committed at once).
Numbers may use `.` or `,`; dates are typed as `YYYY-MM-DD [HH:MI[:SS]]`.

**CLOB columns** (CLOB, NCLOB) open in a full-screen **text editor panel**
instead of the one-line prompt, with the current value and the editor's JOE
keys (blocks, ^Y, undo, paste). **^K X** or **Ctrl-S** saves and runs the
UPDATE; **Esc** cancels — with unsaved changes the first Esc warns and the
second discards them. Saving an empty text sets NULL. The same panel asks for
CLOB columns when inserting a row (**i**). Values are sent as LOBs, so they
may be longer than 32 KB. Windows line ends (CR LF) are kept: the panel
shows plain lines and saving puts the CR LF back; a value you didn't edit is
saved exactly as it was. (Tabs are shown and saved as spaces once you edit
the value.) The record view, too, shows CR LF and CR as line breaks.

In the text editor panel **^K D** saves the text to a file and **^K I** loads
a file, replacing the text (^_ undoes); **^K R** inserts a file at the cursor
and **^K W** writes the marked block to a file. The first name offered is
`table_column.txt` (e.g. `docs_doc.txt`), then the last file used; Tab
completes file names, and another existing file is replaced only after you
confirm. The file holds the text exactly as it is — nothing reaches the
database until you save the panel with ^K X.

**Search and replace** works in the panel as in the SQL editor (see
[Search and files](#search-and-files)): ^K F finds (options **r** replace,
**c** match case, **a** all without asking), ^L finds the next match, ^R
replaces — each match is highlighted and the bottom line asks y / n / a /
Esc. Only the panel's text changes; ^_ undoes the whole replace.

Rows are found by their **ROWID**, so the result must come from one table and
include a `ROWID` column. **e** in the object tree opens such a
query for a table in a new tab (`select rowid, col1, … from table`); in your own SQL write e.g.
`select rowid, e.* from emp e`. Without a ROWID, for joins, computed columns,
binary columns (RAW, BLOB) and read-only connections, **u** says why it can't
edit.

**Inserting and deleting rows.** **i** inserts a new row: sqlcli asks for the
value of each of the result's table columns in turn (`New row: ID (number,
empty = NULL) [1/3]`; Esc cancels the whole insert) and runs `INSERT …
VALUES (:1, …) RETURNING ROWID`. The new row appears below the current one,
with its ROWID, so it can be edited at once. **d** deletes the current row
after a yes/no question (`DELETE … WHERE ROWID = :rowid`). Both work in the
grid and in the record view, in the tab's transaction: F9 commits, F8 rolls
back and puts the grid back as it was (edited values return, inserted rows go,
deleted rows come back). Insert needs a result of one table; delete also
needs its `ROWID` column.

### Record view

**Enter** on a grid row shows that row as a record: one line per column,
long values in full, NULL as `(null)`.

| Key | Action |
|---|---|
| ← / → (^B / ^F) | previous / next record (the field cursor stays on its column) |
| ↓ / ↑ (^N / ^P), Ctrl-↓ / Ctrl-↑, Tab / Shift-Tab | next / previous field (the field cursor) |
| u / Enter | edit the field under the field cursor in the text editor panel, whatever its type (^K X or Ctrl-S saves, Esc cancels; the record view stays open and its bottom line shows the result) |
| i / d | insert a new row / delete this row |
| c | copy the field under the field cursor to the clipboard (the value as it is; NULL copies as empty) |
| C | copy the whole record: one `COLUMN: value` line per field |
| Home (^A) | first record |
| End (^E) | last record; fetches all remaining rows first, like End in the grid |
| PgUp / PgDn (^U / ^V) | back / forward by `ui.record_page` records (default 10) |
| Shift-↑ / Shift-↓, Shift-PgUp / Shift-PgDn, mouse wheel | scroll a record that is taller than the screen |
| Shift-← / Shift-→, Shift-Home | scroll long values sideways by half the width / back to the start (the title shows `chars 63-153/153`) |
| Ctrl-C | stop fetching |
| other keys | close the record view (the grid keeps the record selected) |

Stepping past the last fetched row with → or PgDn fetches the next batch;
PgDn still lands exactly `record_page` records further.

### Fetching rows

A query first fetches `query.max_rows` rows (default 1000). If it has more,
the query stays open on the server, the status says
`1000 row(s) fetched, more available.`, and the row count in the title gets a
`+` (`row 1/1000+`).

* **Scrolling** (arrows, PgDn, mouse wheel) to within a page of the last
  fetched row fetches the next `max_rows` rows.
* **End** fetches all remaining rows in batches of 5000, showing
  `Fetching… N rows` in the status bar, then selects the last row.
* **Ctrl-C** stops a fetch. The rows fetched so far stay in the grid; the
  rest are discarded.
* To always get every row, set `query.fetch_all = true`. Every query then
  fetches all its rows right away, and Ctrl-C stops it in the same way.

Running another statement, rollback (F8) or commit (F9) closes the open query.
The rows already in the grid stay; no more can be fetched.

Every fetched row is held in memory. Fetching millions of wide rows can use
gigabytes, so prefer a `WHERE` clause or watch the counter and press Ctrl-C.

### Exporting

Press **e** in the results pane to save the result to a file. sqlcli asks for
the file name (it offers `result.csv`, then the last name you used); the
extension picks the format:

| Extension | Format |
|---|---|
| `.csv` | comma-separated, header row, quoted where needed (RFC 4180) |
| `.tsv` | tab-separated, header row |
| `.json` | an array of objects, one per row, keys in column order |
| `.xlsx` | Excel workbook (sheet `Result`), up to 1,048,575 rows; a cell holds at most 32,767 characters (longer values are cut) |
| `.xls` | Excel 2003 XML spreadsheet — opens in Excel (which may warn that the content is XML) and LibreOffice; up to 65,535 rows |
| `.sql` | **INSERT statements**, one per row — only for a query of **one table** (see below) |

* **All rows are exported**, not only those on screen: if the query has
  more rows on the server, sqlcli fetches them first (`Fetching all rows for
  export… N`). Ctrl-C stops that and cancels the export.
* NULL is an empty field in CSV/TSV and `null` in JSON. `NUMBER` columns are
  JSON numbers, written exactly as Oracle returned them; everything else is a
  string, dates as `YYYY-MM-DD HH:MI:SS`.
* Duplicate column names (`select a.id, b.id ...`) become `ID` and `ID_2`
  in JSON.
* **INSERT statements** (`.sql`) need a result that comes from one table
  (`select … from emp …`, no joins). sqlcli reads the table's columns and
  writes `INSERT INTO EMP (ID, NAME, …) VALUES (…);` for each row, with only
  the result columns that are columns of the table (`ROWID` and expressions
  are left out). Values are Oracle literals by column type: numbers as they
  are, `TO_DATE(…)` / `TO_TIMESTAMP(…)` for dates and timestamps,
  `HEXTORAW('…')` for RAW, long CLOBs as `TO_CLOB('…') || …` pieces, strings
  quoted (`'O''Brien'`), NULL as `NULL`. BLOB, BFILE, LONG RAW and object
  columns can't be written as literals and are left out (a comment in the
  file names them). The file starts with `SET DEFINE OFF;`, so `&` in values
  isn't taken as a substitution variable, and has no `COMMIT`. It runs as it
  is in sqlcli (F7, `@file`) or SQL\*Plus.
* In **Excel** files the header row is bold and frozen, with an autofilter.
  `NUMBER` columns are numeric cells (values with more than 15 digits, which
  Excel can't keep exactly, stay text), `DATE` and `TIMESTAMP` columns date
  cells shown as `yyyy-mm-dd hh:mm:ss`, NULL an empty cell.
* An existing file is only replaced after you confirm. The file is written
  to a temporary name first, so a failed export never leaves half a file.

The selected row is shown in blue (`ui.selection_color`, a 256-colour number
or `"#rrggbb"`); while the results pane doesn't have focus it stays marked in
dim grey.

### Importing

A **CSV, TSV, XLSX or JSON file** can be loaded into a table — an existing
one, or a new one sqlcli creates from the file.

* **Shift-I in the object tree** on a table imports into that table; on
  anything else sqlcli asks for the table name (offering the file's name),
  existing or new. It first asks for the file (Tab completes).
* **`IMPORT 'file' INTO [owner.]table [DELETE] [SHEET 'name']`** in the SQL
  panel does the same without the preview, also in `@scripts`. `DELETE`
  deletes the table's rows first; `SHEET` picks an XLSX sheet.

| Format | Read as |
|---|---|
| `.csv`, `.txt` | header row; separator detected (`,` `;` tab `\|`); quotes as usual; UTF-8 (with or without BOM), UTF-16, or `import.encoding` |
| `.tsv` | the same, tab-separated |
| `.xlsx` | the active sheet (or `SHEET`), header row; numbers as numbers, date cells as dates (to the microsecond) |
| `.json` | an array of objects, or one object per line; keys are the columns, `null` is NULL, nested values become JSON text |

Old binary `.xls` files can't be read: save them as `.xlsx`.

**The preview** (Shift-I) shows how the file's columns match the table's —
by name, ignoring case, accents, spaces and `-` (`Order Date` matches
`ORDER_DATE`) — which file columns are left out and which table columns get
their defaults, and the first 20 rows as they will be sent, with values that
won't convert in red and how many rows won't. **Enter** imports, **D**
deletes the table's existing rows first (after a question), **Esc** cancels.

**S** writes the import as an **SQL script into a new SQL tab** instead of
loading it: `SET DEFINE OFF;`, commented-out `-- DROP TABLE … PURGE;` and
`-- DELETE FROM …;` lines (remove the `--` to start again), the `CREATE
TABLE` (for a new table), one `INSERT INTO … VALUES (…);` per row with the
values as Oracle literals (numbers as they are, `TO_DATE` / `TO_TIMESTAMP`,
`HEXTORAW`, long CLOBs in `TO_CLOB` pieces, strings quoted, NULL), and at the
end `SELECT * FROM …;` so running it shows the rows. Rows that don't convert
are comments with the reason. Nothing is run: edit the script, run it with F7,
or save it with ^K D (it offers `table.sql`).

**A new table** gets a column per file column: the name from the header
(`Meno zákazníka` → `MENO_ZAKAZNIKA`; reserved words get a `_`), the type
from the values — `NUMBER` if all are numbers (but not codes with leading
zeros like `007`), `DATE` or `TIMESTAMP(6)` if all are dates, else
`VARCHAR2(n CHAR)` sized to the longest value (CLOB beyond 4000). The
preview shows the `CREATE TABLE`. The table is created in an autonomous
transaction, so its DDL doesn't commit the tab's open transaction: rows of
an earlier, uncommitted import stay uncommitted, and F9 / F8 still cover
every import. The new table itself stays after F8 (only its rows go).

**Values** are converted for the column types: numbers may use `.` or `,`
(`import.decimal`: `auto` reads `;`-separated files with a decimal comma)
and group digits (`1 234,50`, `1,234.50`); dates may be ISO
(`2026-01-31`, `2026-01-31 14:30:00.5`) or `import.date_format`
(`dd.mm.yyyy`, with or without a time); RAW is hex; empty values are NULL;
CLOBs may be longer than 32 KB. Invisible characters are not removed from
file values.

**Loading** runs in the tab's transaction in batches of `import.batch_size`
rows — **F9 commits, F8 rolls back the whole import** (with `DELETE`, the
deleted rows come back too). The status line counts the rows (`Importing…
12000 / 50000 rows`); Ctrl-C stops (the rows loaded so far stay in the
transaction). **Rows that don't fit** — a value that doesn't convert, or a
row Oracle refuses (too long, a constraint …) — are skipped and written to
`file.bad` next to the file, as CSV with the row's number, the reason and
its values; the summary says how many (`import.on_error = "stop"` stops at
the first one instead).

### Display rules

* NULL is shown as a grey `(null)`. In Oracle an empty string is NULL.
* Dates: `YYYY-MM-DD HH:MI:SS`. Timestamps with fractional seconds add
  microseconds.
* RAW values are shown as hex, and CLOBs as their text.
* Columns are as wide as their widest value, capped at 50 characters. Longer
  values are cut with `…`. Use Enter (record view) to see the full value.
  Line breaks inside values are shown as `⏎`.

For DML and DDL the pane shows messages like `3 row(s) updated.`, with the
elapsed time. Errors are shown in red, starting with the Oracle error code.

### DBMS_OUTPUT

Output from `DBMS_OUTPUT.PUT_LINE` is shown in the results pane, below the
statement's message, like `SET SERVEROUTPUT ON` in SQL*Plus:

```
PL/SQL procedure successfully completed.  (3ms)
── Output (2 line(s)) ──
Hello from PL/SQL
second line
```

* It is collected after every statement: PL/SQL blocks, `CALL`, DML that
  fires triggers, and queries calling functions that print.
* If a block fails, the lines it printed before the error are shown below
  the error message.
* F7 (whole script) shows the output of all statements together.
* Long output scrolls: arrows, PgUp/PgDn, Home/End and the mouse wheel move
  through it, and ← / → scroll long lines sideways. The title shows
  `lines 1-15/202`.
* When a query produced both rows and output, the grid is shown and the
  title says `o: DBMS_OUTPUT`. Press **o** in the results pane to switch.
* There is no size limit (`DBMS_OUTPUT.ENABLE(NULL)`). Set
  `query.dbms_output = false` to turn collection off.

## 10. SQL history

Every statement you run is saved, whether it succeeded or failed, with:
connection name, SQL text, start time, duration, row count and error message.

Press **F6** to open the history browser:

| Key | Action |
|---|---|
| type text | filter: show entries whose SQL contains the text (case-insensitive) |
| Backspace / ^Y | delete last filter character / clear filter |
| ↑ / ↓, PgUp / PgDn | select |
| Enter | add the selected SQL at the end of the SQL panel, after a blank line, with the cursor on it (F5 runs it) |
| Tab | insert the selected SQL at the cursor |
| ^R | replace the whole SQL panel with the selected SQL |
| Del | delete the entry from history |
| Esc / F6 | close |

Each line shows when the statement ran, the connection, its **run time**
(`42ms`, `3.2s`, `1m23s`) and the SQL; failed statements are marked `✗`. The
lower part shows the full SQL of the selected entry with its exact run time
in milliseconds and row count, or its error.

The browser shows the newest `history.max_entries` entries (default 500). The
database itself is never trimmed automatically. It is a normal SQLite file,
so you can query it directly:

```sh
sqlite3 ~/.local/state/sqlcli/history.db \
  "select datetime(executed_at/1000,'unixepoch','localtime'), connection, sql
     from history where error = '' order by id desc limit 20"
```

Table layout:

| Column | Type | Content |
|---|---|---|
| id | INTEGER | auto-increment key |
| connection | TEXT | connection name |
| sql | TEXT | statement as sent to Oracle |
| executed_at | INTEGER | start time, Unix milliseconds |
| duration_ms | INTEGER | elapsed time |
| rows | INTEGER | rows fetched or affected |
| error | TEXT | error message, empty on success |

### Sessions (F10)

A session is the set of open SQL tabs: for each tab its connection and its
SQL text, plus which tab was active. Sessions are stored
in the same SQLite file as the history.

Press **F10** or **^K E** to open the session window, or **Ctrl-S** to save
the open tabs straight away.

Once a session is loaded or saved it is the **current session**: its name is
shown in the top-left corner of the screen (before the tab list when several
tabs are open), and **Ctrl-S saves it again at once**, without asking. Without
a current session Ctrl-S asks for a name. To save under another name, use `s`
in the session window. Deleting the current session clears its name.

With `ui.save_session_on_exit = true` (the default) the current session is
also **saved when you quit** sqlcli (^K X, Ctrl-C, closing the last tab), and
the terminal shows `sqlcli: session "NAME" saved` afterwards. Without a
current session nothing is saved. Set it to `false` (or `"no"`) to turn this
off. It lists saved sessions, newest
first, with the time they were saved, the number of tabs and their
connections.

| Key | Action |
|---|---|
| s / Ctrl-S | save the open tabs as a session (asks for a name; offers the current session's name or the date and time; asks before overwriting) |
| Enter | load the selected session: it replaces the open tabs, reconnects each one and puts every tab's cursor at the top-left corner |
| d / Del | delete the selected session (asks first) |
| Esc / F10 | close the window |

Loading closes the current tabs' sessions. If a transaction is open, sqlcli
asks first, because it will be rolled back; while a statement is running,
loading is refused. A tab whose connection is no longer in the config file
opens unconnected, and the status bar names the missing connection.

Some terminals use F10 themselves (e.g. to open their menu); turn that off in
the terminal's settings if F10 doesn't reach sqlcli.

## 11. Configuration file

Location: `~/.config/sqlcli/config.toml` (or `$XDG_CONFIG_HOME/sqlcli/config.toml`,
or the path given with `-config`). It is plain TOML, so you can edit it in
any text editor. Changes take effect the next time you start sqlcli.

Complete example with all settings (the repository's
[`config.example.toml`](config.example.toml) is a commented copy to start from):

```toml
[oracle]
  # Instant Client directory. Empty = use $ORACLE_HOME.
  lib_dir = "/usr/local/oracle"

[editor]
  tab_width = 4          # spaces inserted by Tab, also used to expand pasted tabs
  auto_indent = true     # Enter keeps the indentation of the current line
  syntax_highlight = true  # colour SQL; also "yes" / "no"
  completion = true      # code completion (Ctrl-Space, or while typing); also "yes" / "no"

[query]
  max_rows = 1000        # rows per fetch; more are fetched when you scroll or press End
  fetch_all = false      # true = fetch all rows of every query right away
  timeout_seconds = 0    # cancel statements after N seconds; 0 = never
  auto_commit = false    # true = commit every statement immediately
  dbms_output = true     # show DBMS_OUTPUT in the results pane
  substitution = true    # SQL*Plus &variables (SET DEFINE ON at start); also "yes" / "no"

[ui]
  mouse = true           # mouse wheel scrolls; hold Shift to select text with the mouse
  show_connections = true  # connections panel visible at start (F2 toggles it)
  record_page = 10       # records PgUp / PgDn move in the record view
  save_session_on_exit = true  # save the current session when quitting; also "yes" / "no"
  selection_color = "24" # selected result row background: 0-255 or "#rrggbb"

[history]
  path = ""              # SQLite file; empty = ~/.local/state/sqlcli/history.db
  max_entries = 500      # entries listed in the history browser

[[connections]]
  name = "ora"
  user = "men"
  password_env = "SQLCLI_PASSWORD"   # read password from this variable
  connect_string = "net.ora.sk"      # TNS alias

[[connections]]
  name = "prod-readonly"
  user = "report"
  password = "secret"                # stored in plain text
  connect_string = "dbhost:1521/PROD"
  read_only = true                   # only SELECT / WITH / EXPLAIN / DESC

[[connections]]
  name = "admin"
  user = "sys"
  password_env = "ORA_SYS_PW"
  connect_string = "dbhost:1521/ORCLPDB1"
  sysdba = true                      # connect AS SYSDBA
```

### Connection settings

| Key | Required | Meaning |
|---|---|---|
| `name` | yes | label shown in the list and used with `-c` |
| `user` | yes | database user |
| `connect_string` | yes | TNS alias, Easy Connect string, or full descriptor |
| `password` | no | password in plain text |
| `password_env` | no | environment variable holding the password; used instead of `password` when the variable is set |
| `read_only` | no | refuse everything except queries |
| `sysdba` | no | connect with the SYSDBA role |

### Keyboard shortcuts

The global commands can be moved to other keys in a `[keys]` section: each
action takes one key or a list of keys. A configured action loses its
default keys (so `run = "ctrl+t"` makes F5 do nothing); actions you don't
list keep theirs.

```toml
[keys]
  run = ["f5", "ctrl+t"]   # keep F5, add Ctrl-T
  commit = "alt+c"
  rollback = "alt+r"
  help = "f11"
```

Keys are written as sqlcli names them: `f1` … `f12`, `ctrl+s`, `alt+x`,
`shift+tab`, `ctrl+shift+up`, `ctrl+pgdown`; case and `-` instead of `+`
don't matter (`Ctrl-T`). Start sqlcli with `SQLCLI_DEBUG_KEYS=1` to see the
name of each key you press in the status line. An unknown action, an empty
list or a key given to two actions is an error when sqlcli starts. The
bottom-line hints show the configured keys. Keys inside a panel (e.g. `u`,
`c` in the results), the editor's JOE keys and the `^K` commands can't be
changed.

| Action | Default keys | Command |
|---|---|---|
| `help` | `f1` | help screen |
| `connections` | `f2` | show / hide the connections panel |
| `results` | `f3` | show / hide the results panel |
| `sql` | `f4` | show / hide the SQL panel |
| `run` | `f5`, `ctrl+enter`, `alt+enter` | run the statement at the cursor (or the block) |
| `explain` | `shift+f5` | explain plan of the statement at the cursor |
| `ai_fix` | `shift+f6` | AI fixes the statement that failed |
| `ai_generate` | `shift+f7` | AI writes SQL for the comment at the cursor |
| `ai_status` | `shift+f8` | AI status: running requests (stop them), recent ones, log file |
| `history` | `f6` | SQL history |
| `run_all` | `f7` | run the whole SQL panel |
| `rollback` | `f8` | rollback |
| `commit` | `f9` | commit |
| `sessions` | `f10` | session window |
| `save_session` | `ctrl+s` | save the session |
| `object_tree` | `f12` | jump to the object tree |
| `next_tab` | `ctrl+pgdown` | next SQL tab |
| `prev_tab` | `ctrl+pgup` | previous SQL tab |
| `panel_left` | `ctrl+left` | panel to the left |
| `panel_right` | `ctrl+right` | panel to the right |
| `panel_up` | `ctrl+up` | panel above |
| `panel_down` | `ctrl+down` | panel below |
| `prev_panel` | `shift+tab` | previous panel |
| `cancel` | `ctrl+c` | cancel the running statement |

## 12. Files and locations

| File | Default location | Override |
|---|---|---|
| configuration | `~/.config/sqlcli/config.toml` (Windows: `%APPDATA%\sqlcli\config.toml`) | `-config`, `$XDG_CONFIG_HOME` |
| SQL history | `~/.local/state/sqlcli/history.db` (Windows: `%LOCALAPPDATA%\sqlcli\history.db`) | `history.path`, `$XDG_STATE_HOME` |
| TNS aliases | `$TNS_ADMIN/tnsnames.ora` | Oracle standard |

## 13. Key reference

### Global

| Key | Action |
|---|---|
| F1 | help |
| F2 | show / hide connections panel |
| F3 | show / hide results panel |
| F4 | show / hide SQL panel |
| F5 | run block or statement under cursor |
| F7 | run whole buffer |
| Shift-F5 | explain plan of the statement under cursor |
| F6 | history browser |
| F10 / ^K E | sessions: load / save / delete |
| Ctrl-S | save the open tabs as a session |
| F8 / F9 | rollback / commit |
| Ctrl-C | cancel running statement; otherwise quit |
| ^K X | quit |
| ^K O | new tab on the same connection |
| ^K N / ^K P, Ctrl-PgDn / Ctrl-PgUp | next / previous tab |
| Alt-1 … Alt-9 | go to tab |
| ^K Q | close tab (last tab: quit) |
| e (results pane) | export result to .csv / .tsv / .json / .xlsx / .xls / .sql |

### Editor

| Key | Action | Key | Action |
|---|---|---|---|
| ^B ^F ^P ^N | move | ^D | delete char |
| ^A ^E | line start / end | ^Y | delete line |
| ^Z ^X | word left / right | ^W ^O | delete word right / left |
| ^U ^V | page up / down | ^J | delete to end of line |
| ^K U ^K V | top / end of buffer | ^_ ^^ | undo / redo |
| ^K L | go to line | ^K F, ^L, ^R | find, find next, replace |
| ^K B ^K K | block begin / end | ^K C ^K M ^K Y | copy / move / delete block |
| ^K A | clear block | ^K W | write block to file |
| ^K D | save SQL panel to file | ^K I / ^K R | load file / insert file at cursor |
| Ctrl-Space | code completion | Tab / Enter | accept completion |

### Input line (questions on the bottom line)

| Key | Action |
|---|---|
| Enter | accept |
| Esc, Ctrl-C, ^G | cancel |
| ← → ^B ^F, Home End ^A ^E | move |
| Backspace, ^D, ^Y | delete left / delete right / clear |

## 14. Troubleshooting

**`DPI-1047: Cannot locate a 64-bit Oracle Client library`**
Instant Client was not found. Set `ORACLE_HOME` to the Instant Client
directory (the one containing `libclntsh.so`) or set `oracle.lib_dir` in the
configuration file.

**`ORA-12154: could not resolve the connect identifier`**
The TNS alias is unknown. Check that `TNS_ADMIN` points to the directory with
`tnsnames.ora` and that the alias is spelled correctly, or use an Easy Connect
string (`host:port/service`) instead.

**`ORA-12541: Cannot connect. No listener`**
The host or port is wrong, or the database listener is down.

**`ORA-01017: invalid username/password`**
Wrong credentials. Oracle passwords are case-sensitive. If you use
`password_env`, check that the variable is exported in the shell that starts
sqlcli. Repeated failures can lock the account.

**A key does nothing (e.g. ^_ undo or F-keys)**
Some terminals or tmux configurations intercept or translate keys. Try the
alternatives listed in [section 6](#6-the-sql-editor-joe-keys), or check your
terminal's key settings. With tmux, `set -g extended-keys on` helps with
Ctrl combinations.

**A statement takes too long**
Press Ctrl-C to cancel it, or set `query.timeout_seconds`.

**I can't select text with the mouse**
sqlcli uses the mouse wheel, so the terminal passes mouse clicks to it. Hold
Shift while selecting (most terminals), or set `ui.mouse = false`.

**A PL/SQL block fails, or F5 runs too much**
Finish every PL/SQL block with a line holding only `/`. Until that line, sqlcli
treats everything after `BEGIN` or `DECLARE` as part of the block.

## 15. Development and tests

```
cmd/sqlcli/          entry point, command-line options
internal/config/     TOML configuration
internal/db/         Oracle access (godror), statement splitting
internal/editor/     JOE-style editor
internal/export/     CSV / TSV / JSON / XLSX / XLS / SQL export
internal/importer/   CSV / TSV / XLSX / JSON import
internal/ai/         AI completion: Ollama (GPU / CPU) and Claude providers, schema context
internal/history/    SQLite history store
internal/ui/         Bubble Tea user interface
```

```sh
make build        # build ./sqlcli
make build-windows  # build sqlcli.exe for Windows (needs mingw-w64)
make test         # unit + integration tests (reads test.env if present)
make test-unit    # unit tests only
```

Integration tests run against a real database when these variables are set.
`make test` reads them from `test.env`, which is git-ignored:

```sh
SQLCLI_TEST_CONNECT=net.ora.sk
SQLCLI_TEST_USER=men
SQLCLI_TEST_PASSWORD=...
```

The integration tests change nothing permanently. Write tests use an Oracle
private temporary table (`ORA$PTT_...`), which exists only in the test session.
