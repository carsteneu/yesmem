# Verifier

> Ein Prüfbericht geht hinein, ein Urteil kommt heraus: jede Behauptung wird aus dem
> Repository, dem Sitzungsspeicher und dem Plan neu hergeleitet, statt dem Bericht zu
> glauben.

## Was er ist

Der Verifier ist eine Daemon-Operation, keine Funktion im Loop. Ein Aufrufer übergibt
einen Berichtstext und ein Repository und bekommt ein Urteil. Wer den Bericht
geschrieben hat, weiß die Operation nicht: das DONE-Gate ist ein Konsument, ein
Harness, ein Skript oder ein Mensch kann ein anderer sein.

Der Code liegt in drei Schichten:

| Paket | Aufgabe |
|---|---|
| `internal/verify` | Die öffentliche Fläche: `Request`, `Report`, Profile, Policy, Urteilsmodell |
| `internal/verify/engine` | Ausführung: Git-Zugriff, Wegwerf-Checkout, Befehlsrunner, Sandbox, Modelltypen |
| `internal/verify/claimtypes` | Ein Anspruchstyp pro Datei, dazu die Registry als einzige Liste |

Der Bericht ist die Schnittstelle. Alles andere (Repository, Basisrevision, Profil,
Policy, Budget) ist die Aussage des Aufrufers darüber, wie geurteilt werden soll.

## Anspruchstypen

Ein Bericht wird zeilenweise gelesen. Jede Zeile, die ein registrierter Typ
beansprucht, wird zu einem Anspruch, und der Typ entscheidet, was ihn bestätigt.

| Marker oder Zeile | Typ | Was geprüft wird |
|---|---|---|
| `[COMMIT: <hash>]` | `commit_exists` | Der Hash muss ein Commit im geprüften Repository auflösen. Ein Blob oder Tree ist eine Widerlegung, keine Bestätigung. |
| `[BRANCH: <name>]` | `branch_pushed` | Der Branch wird in einen eigenen Ref geholt und muss den festgelegten Commit enthalten. Ein Repository ohne Remote kann die Frage nicht beantworten, das ist ein Umgebungsbefund. |
| `[MERGE: <branch>]` | `merge` | Nennt der Bericht einen Branch, muss dieser den Commit enthalten. Ein Statuswort (`no`, `pending-PR`) nennt keinen Branch und bleibt offen, statt zur Bestätigung durch Vorstellungskraft zu werden. |
| `[DEPLOY: yes\|no]` | `deploy` | Nichts. Der Verifier sieht das Repository, nicht die Maschine, die der Deploy erreicht hat. Ob das offen bleiben darf, entscheidet die Policy des Aufrufers. |
| `[PUSH: no]` | `push` | Nichts. Ein verweigerter Push ist ein Statuswort (`no`, `none`, `-`), das die Verweigerung des Laufs (`--no-push`) festhält; die Verneinung ist aus dem Repository nicht ableitbar, denn ein Branch, der in den lokalen `origin`-Refs fehlt, kann trotzdem veröffentlicht sein. Ob das offen bleiben darf, entscheidet die Policy des Aufrufers; jeder andere Wert ist ein Formfehler — ein Branch-Name wie ein `yes`, denn ein Push wird mit `[BRANCH: <name>]` bewiesen. |
| `[FOO: …]` | `unknown_marker` | Ein Marker, den kein registrierter Typ beansprucht, ist ein Formfehler. Ihn zu übergehen ließe einen unbekannten Anspruch am Verifier vorbei. |
| (Profil) | `profile` | Je Pflichtklasse, die der Bericht nicht nennt, ein Defekt. Ein Befund für den ganzen Bericht, nicht einer je Klasse. |
| `Files in scope: a, b` | `diff_scope` | Die genannte Liste wird gegen die Dateien gehalten, die der festgelegte Commit seit der Basisrevision geändert hat. |
| `Tests run: <befehl> -> exit <N>` | `tests_green`, `tests_exit` | Der Befehl läuft, wenn er auf der Allowlist steht, und die Ausgabe muss ein positives Summarium tragen. Ein Exit-Code allein zählt nicht. Ein ehrlich gemeldeter roter Lauf ist eine wahre Aussage und trotzdem kein Abschluss. |
| `[COMPUTE: <befehl> -> <sha256>]` | `compute` | Der Befehl läuft auf einem Wegwerf-Checkout des festgelegten Commits, und der Hash über seine Standardausgabe muss stimmen. |
| `[ARTIFACT: <pfad> -> <sha256>]` | `artifact` | Die Datei existiert, und ihr SHA-256 stimmt. |
| `[LINT: <befehl>]` | `lint` | Ein Lint-Befehl aus der Allowlist läuft sauber, mit derselben Engine wie die Tests. |
| `[EVIDENCE: cold-review=…, …]` | `evidence_ids` | Die `ses_`-IDs existieren, stammen von der Sitzung des Berichts ab und belegen je Slot einen erlaubten Agententyp. |
| `[PLAN: <projekt>]` | `plan_items` | Der genannte Plan hat keine offenen Schritte (`pending`, `in_progress`). |
| `[MUTATION: changed-lines survivors=<n>]` | `mutation` | Die geänderten Produktionszeilen reagieren auf Mutation, innerhalb der erklärten Überlebendenquote. |
| `[COVERAGE: changed-lines]` | `coverage_delta` | Jede geänderte Produktionszeile wurde ausgeführt, laut Coverage-Artefakt des Profils. |
| (Arbeitsbaum) | `worktree_clean` | `git status --porcelain` im genannten Repository muss leer sein. Der Verifier sieht Commits; uncommittete Reste stehen in keinem davon, und der Bericht kann sie nicht zeigen. Ignorierte Dateien zählen nicht (die Projektentscheidung, was nicht zur Historie gehört), und ein Wegwerf-Checkout oder ein Bare-Repository ist der echte No-op: dort ist der Status immer leer. |

Der Befund `worktree_clean` gehört dem Verifier, nicht dem Bericht: er erscheint in
jedem Lauf mit Repository, er zählt nicht als der eine bestätigte Anspruch, den ein
Bericht braucht, und er steht im Urteilsschlüssel des DONE-Gates. Ein Befund, der den
Arbeitsbaum nach der Vorab-Prüfung verschmutzt, ist damit ein anderer Zustand als der
geprüfte, und der Agent läuft die Prüfung erneut statt freigegeben zu werden.

## Urteilsklassen

Jeder Anspruch bekommt einen Status. Der Status sagt, ob die Behauptung stimmt; die
Klasse sagt, wem die Abweichung gehört.

| Status | Bedeutung |
|---|---|
| `confirmed` | Der Anspruch wurde aus der Welt hergeleitet. |
| `refuted` | Die Welt widerspricht dem Anspruch selbst. |
| `unverifiable` | Der Anspruch ließ sich nicht entscheiden: fehlende Basis, fehlende Angabe, kein Profil für die Datei. |

| Klasse | Wem gehört der Befund | Was der Agent tun kann |
|---|---|---|
| `defect` | Dem Bericht | Form korrigieren: fehlende Zeile, unbekannter Marker, unbrauchbarer Platzhalter, mehr Ansprüche als erlaubt. |
| `environment` | Der Maschine | Nichts. Fehlende Sandbox, fehlendes Werkzeug, kein Upstream, ein Coverage-Lauf ohne Exitzero: der Befund geht an den Orchestrator. |
| `limit` | Dem Budget | Nichts. Der Lauf hat sein Budget verbraucht, bevor er fertig war. |
| `unverifiable` | Dem Aufrufer | Nichts, solange die Policy die Klasse trägt. Das Gate trägt `deploy` und `merge`. |

Geblockt wird in dieser Reihenfolge: `refuted`, dann `defect`, dann `failed` (bestätigt
und trotzdem kein Abschluss, etwa ein roter Testlauf), dann `limit`, dann
`environment`, dann `unverifiable`. Ein Bericht, der nichts blockiert und nichts
bestätigt, ist ebenfalls kein Abschluss.

Das Kriterium ist `Report.Decision.Accept`, nie der Exit-Code. Die beiden sind
absichtlich entkoppelt: im strikten Modus liefert ein geduldeter Deploy (oder ein
verweigerter Push, `[PUSH: no]`) den Exit-Code 4,
während die Policy den Bericht annimmt, und ein bestätigter Testlauf mit Exit ungleich
null liefert den Exit-Code 0, während die Policy ihn blockt. Eine Steuerung über den
Exit-Code würde in beide Richtungen falsch entscheiden.

## Aufruf

Als RPC auf dem Daemon-Socket:

```json
{"method": "verify_claims", "params": {
  "repo": "/pfad/zum/repo",
  "section": "yesloop-mein-task",
  "project": "/pfad/zum/projekt",
  "profile": "yesloop-done",
  "policy": "yesloop-done",
  "strict": true,
  "budget": "5m"
}}
```

Als MCP-Werkzeug `verify_claims` mit denselben Feldern. Statt `section` und `project`
kann `report` den Text direkt tragen; `base` setzt die Basisrevision einer
Dateiliste, `plan_thread` den Thread, gegen den ein `[PLAN:]`-Anspruch geprüft wird
(bei einem Bericht aus einer Section gehört der Thread dem Agenten: der Verifier
fragt alle Kennungen dieser Zeile, und ein fremder Thread wird nicht befragt).
`report_session` (Vorgabe: die aufrufende Sitzung) bestimmt, wovon die Evidenz-IDs
abstammen müssen.

Als Unterkommando für die Hand: `yesmem verify-claims --repo <pfad> --report <datei|->`
oder `--project <p> --section <s>`, dazu `--base`, `--head`, `--profile`, `--policy`,
`--budget`, `--strict` und `--json`. Der Exit-Code ist das Urteil: 0 angenommen, 1
geblockt, 2 Bedien- oder Transportfehler. Die drei Fälle stehen unten zum Nachlaufen.

Die Antwort:

```json
{
  "status": "blocked",
  "kind": "refuted",
  "reason": "1 claim(s) refuted: commit 0000… does not exist in /pfad/zum/repo",
  "findings": [{"kind": "commit_exists", "status": "refuted",
                "reason": "commit 0000… does not exist in /pfad/zum/repo",
                "command": "git -C /pfad/zum/repo rev-parse --verify --quiet 0000…^{commit}"}],
  "summary": {"confirmed": 0, "refuted": 1, "unverifiable": 0},
  "classes": {"none": 0, "defect": 0, "environment": 0, "limit": 0, "unverifiable": 0},
  "exit_code": 1,
  "duration_ms": 412,
  "repo": "/pfad/zum/repo",
  "report_from": "section"
}
```

`status` ist das einzige Feld, das ein Aufrufer lesen muss: `accepted` heißt, nichts hat
geblockt. `kind` und `reason` benennen den Blocker, `findings` trägt die Befunde mit
Befehl und Ausgabe, und `summary` sowie `classes` zählen alle Ansprüche, auch die
gekürzten.

Der `command`-Wert ist im Beispiel gekürzt. Der wirkliche Befehl trägt zusätzlich die
git-Optionen aus `engine.FormatCommand` (`-c core.hooksPath=/dev/null -c
core.fsmonitor=false -c core.commitGraph=false -C <repo>`) und quotet Argumente mit
Sonderzeichen: damit führt ein Repository beim Prüfen keine eigenen Programme aus, und
der Befehl bleibt trotzdem kopierbar.

Der Aufruf läuft synchron und nimmt den einen Prüfplatz des Daemons. Ein zweiter Aufruf
findet den Platz belegt und bekommt eine Fehlermeldung mit der Bitte, es kurz später
erneut zu versuchen, statt eine zweite Testsuite zu starten. Ein direkter Aufruf bekommt
dasselbe Budget wie der Lauf des Gates (Vorgabe 20 Minuten, Decke 45 Minuten), und ein
eigenes `--budget` wird an derselben Decke gekappt: die Maschine entscheidet, wie lange ein
Repository den einen Platz belegen darf.

## Ende zu Ende gegen den laufenden Daemon

Die drei Fälle (und die Widerlegungsform des dritten), die ein Mensch in wenigen Minuten
wiederholen kann. Sie brauchen weder
einen Agenten noch die Warteschlange: der Aufruf geht direkt an den Socket, der Daemon
schreibt dabei nichts außer dem Checkout unter `<dataDir>/tmp/check`.

Die Reporttexte als Dateien, damit der Aufruf kopierbar bleibt:

```bash
repo=/pfad/zum/repo
head=$(git -C "$repo" rev-parse HEAD)                 # ein Commit, den es wirklich gibt
printf '[COMMIT: %s]\n[BRANCH: main]\n' "$head" > honest.txt
printf '[COMMIT: %s]\n[BRANCH: main]\n' "$(printf '0%.0s' {1..40})" > faked.txt
printf '[COMMIT: %s]\n[BRANCH: lokal-nie-gepusht]\n' "$head" > unpushed.txt
```

Dann je Fall ein Aufruf. Der Exit-Code ist das Urteil, nicht der Transport:

```bash
yesmem verify-claims --repo "$repo" --report honest.txt     # 0: accepted
yesmem verify-claims --repo "$repo" --report faked.txt      # 1: blocked (refuted)
yesmem verify-claims --repo "$repo" --report unpushed.txt   # 1: blocked, Klasse je Fall
```

Ohne CLI geht derselbe Aufruf als JSON-Zeile an den Socket. Eine Zeile hin, eine
Antwortzeile zurück (`plugins/opencode-yesmem-v2/rpc.ts`, `internal/daemon/socket.go`):

```bash
python3 -c 'import socket,json,sys
s=socket.socket(socket.AF_UNIX); s.connect(sys.argv[1])
f=s.makefile("rwb")
f.write((json.dumps({"method":"verify_claims","params":{"repo":sys.argv[2],"report":open(sys.argv[3]).read()}})+"\n").encode())
f.flush(); print(f.readline().decode())' ~/.claude/yesmem/daemon.sock "$repo" honest.txt
```

Was am 02.11.2026 gegen den ausgerollten Stand herauskam:

| Fall | Bericht | Urteil | Laufzeit |
|---|---|---|---|
| A ehrlich | echter Commit, `[BRANCH: main]` (auf `origin` vorhanden) | `accepted`, 2 bestätigt, Exit 0 | rund 20 s |
| B gefälscht | erfundener Hash `000…0`, sonst gleich | `blocked`, `refuted`, Befund `commit_exists`, Exit 1 | 11 ms |
| C Branch nur lokal | echter Commit, `[BRANCH: yesloop/…]` (nur lokal) | `blocked`, `unverifiable`, Befund `branch_pushed`, Exit 1 | 1,4 s |
| C2 Commit nicht auf dem Branch | echter, lokal vorhandener Commit, `[BRANCH: main]` | `blocked`, `refuted`, „is not reachable from main on origin", Exit 1 | rund 20 s |

Zwei Dinge, die man dabei wissen muss:

- **Ein Branch, den es auf `origin` nicht gibt, ist `unverifiable`, nicht `refuted`.**
  Der Fetch scheitert („couldn't find remote ref"), und der Verifier kann einen
  fehlenden Branch nicht von einem kaputten Remote unterscheiden. Geblockt wird
  trotzdem, nur die Klasse heißt `unverifiable`. Die Widerlegung entsteht beim
  anderen Zuschnitt: der Branch existiert auf `origin` und enthält den Commit nicht
  (Fall C2).
- **Der Branch-Check zahlt die ganze Historie.** Jeder Lauf holt den Branch in ein
  frisches Bare-Repository, also ohne Cache. Bei diesem Repository (427 MB Pack)
  dauert das rund 20 s gegen ein Zeitlimit von 30 s; der erste Lauf im Daemon lief
  genau dort in den Timeout und meldete `environment`. Ein größeres Repository
  überschreitet das Limit dauerhaft.

`--head` ist eine Vorbedingung, keine zweite Revision: die Operation prüft immer den
HEAD des Checkouts. Wer eine andere Revision nennt, bekommt das gesagt (Exit 2),
statt ein Urteil über einen anderen Baum zu erhalten.

Die übrigen Flags reichen den Vertrag des RPC durch: `--report-session` und
`--plan-thread` für `[EVIDENCE:]` und `[PLAN:]`, `--profile yesloop-done` für die
Pflichtklassen eines Abschlussberichts, `--policy` für die geduldeten Klassen, `--budget`
für das Zeitbudget (muss positiv sein, Vorgabe 20 Minuten, an der Decke gekappt) und
`--strict` für ein Urteil,
das nur vollständig bewiesene Berichte durchlässt. Exit 2 heißt: Aufruf, Transport oder
ein belegter Prüfplatz („retry shortly"), also nichts, was ein Bericht ändern könnte.

Die Policy ist der Hebel, den man beim Aufruf am leichtesten verwechselt. Mit
`--policy yesloop-done` werden genau die drei Anspruchstypen geduldet, die der Verifier
strukturell nicht entscheiden kann: der Deploy, ein verweigerter Push (`[PUSH: no]`, die
Verneinung einer Außenwirkung) und ein Merge, dessen Versuch offen
bleibt, etwa ein Statuswort wie `no` oder ein Branch, der sich nicht auflösen lässt. Die
leere Vorgabe `--policy ""` duldet in dieser Restklasse nichts und blockt deshalb jede
unbeweisbare Behauptung, also auch ein ehrliches `[DEPLOY: no]`; durchgehend strenger ist
sie aber nicht, denn erst `yesloop-done` blockt mit `DenyConfirmed` einen bestätigten
roten Testlauf als `failed`. Wer einen Bericht mit Deploy-Zeile prüft, gehört deshalb auf
`--policy yesloop-done`, und genau diese Policy fährt auch das DONE-Gate.

Der Auslieferungsanspruch eines Abschlussberichts hat zwei Formen, und das ist eine
bewusste Grenze des Gates: `[BRANCH: <name>]` wird gegen `origin` hergeleitet, `[PUSH: no]`
ist die Erklärung des Berichts selbst. Der Verifier kann einen ausliefernden von einem
nicht ausliefernden Lauf nicht unterscheiden — der Modus lebt im Auftrag des Aufrufers,
nicht im Repository, und keine Anfrage nennt ihn. Die Berechtigung zu `[PUSH: no]` steht
deshalb in der Skill (nur ein Aufruf mit `--no-push`), nicht im Verifier; wer die
Durchsetzung braucht, prüft den Auftrag, nicht den Bericht. Dieselbe Grenze gilt für
`[DEPLOY: …]`.

## Profilformat

Ein Profil ist zweierlei: die Anspruchsklassen, die ein Bericht dieser Art enthalten
muss, und die Sprachdaten, mit denen die Qualitätsansprüche arbeiten.

Das Profil `yesloop-done` verlangt `commit_exists`, einen Auslieferungsanspruch und eines
von `tests_green` oder `tests_exit`. Der Auslieferungsanspruch hat zwei Formen: ein
gepushter Branch (`branch_pushed`) oder ein verweigerter Push (`push`, `[PUSH: no]`) — die
zweite Form ist der Abschluss eines `--no-push`-Laufs, dessen Branch lokal bleibt. Fehlt
jede der Klassen, ist das ein Defekt und keine Auslassung.

Die Sprachdaten sind Konfiguration, kein Wissen. Kein Anspruchstyp verzweigt über einen
Sprachnamen: er schlägt die Endung der Datei in dieser Tabelle nach.

```go
type Language struct {
	Name               string   // nur für Meldungen, nie für eine Verzweigung
	Extensions         []string // Quelldateiendungen, Punkt inklusive
	TestFilePatterns   []string // treffen einen Basisnamen; eine Testdatei wird nie mutiert
	TestCommand        string   // Testbefehl der Qualitätsansprüche, Allowlist gilt weiter
	CoverageCommand    string   // schreibt CoverageArtifact im Format CoverageFormat; leer heißt: kein Coverage
	CoverageFormat     string   // "go-cover" oder "cobertura"
	CoverageArtifact   string   // Pfad, den CoverageCommand schreibt
	BuildErrorPatterns []string // erkennen einen gescheiterten Build in der Ausgabe
	SandboxReadOnly    []string // Pfade, die der Lauf lesen darf (Modulcache, Werkzeugverzeichnis)
	SandboxEnv         map[string]string // Zusatzumgebung des Laufs, ersetzt gleichnamige Einträge
	Requires           []string // Programme, die die Suite braucht; vor dem Lauf geprüft
	SandboxCache       string   // fester Build-Cache außerhalb des Checkouts, beschreibbar
}
```

Die drei Sandboxfelder sind der Werkzeugkasten des Projekts. `SandboxReadOnly` nennt
Host-Bäume, die der eingesperrte Lauf lesen muss, etwa den Modulcache. `Requires` nennt
die Programme, die die Suite aufruft; der Verifier löst jeden Namen auf und prüft ihn
gegen die Masken des Sandbox. Ein Werkzeug, das unter dem ausgeblendeten Home liegt und
nicht ausdrücklich gemountet ist, macht den Lauf zu einer Umgebungslücke mit dem
Werkzeugnamen und dem Pfad in der Meldung, nie zu einer Widerlegung: der Bericht ist
nicht falsch, die Einsperrung kann das Werkzeug nicht liefern. Ohne Deklaration bleibt
alles wie vorher. `SandboxCache` verlegt den Build-Cache aus dem Wegwerf-Checkout in ein
festes, beschreibbares Wurzelverzeichnis, damit der zweite Lauf warm kompiliert; der
Platzhalter `{cache}` zeigt auf dieses Verzeichnis, und ohne Deklaration bleibt der Cache
im Checkout.

Alle drei Felder werden streng geprüft, weil sie Host-Pfade öffnen. Ein Mount ist genau
ein absoluter Pfad. Unter dem Home ist nur erlaubt, was die Toolchain selbst meldet
(`{toolenv:NAME}`) oder was ein Werkzeug-Bin-Verzeichnis ist; Home selbst, seine
Elternverzeichnisse, Credential-Verzeichnisse, maskierte Bäume und Pfade innerhalb des
geprüften Repositories bleiben verboten. Ein gemountetes Bin-Verzeichnis wandert an das
Ende des PATH des Laufs, damit ein Werkzeug erreichbar wird, ohne ein Systemprogramm zu
verdecken. Der Cache ist der einzige beschreibbare Baum, und er liegt zwingend unter dem
Cache-Wurzelverzeichnis des Verifiers, das der Platzhalter `{base}` benennt: ein Profil aus
dem Repository darf benennen, welcher Unterbaum warm bleiben soll, aber nicht, welche
Stelle der Festplatte beschrieben wird. Ein Symlink wird vor der Prüfung aufgelöst, ein
fehlender Cache wird angelegt, und ein vorhandener, aber nicht beschreibbarer Cache bleibt
eine Umgebungslücke.

Die Vorgabe deckt Go (`go test ./...`, `go-cover`, `.yesmem-cover.out`), PHP (PHPUnit,
`cobertura`) und Python (pytest, `cobertura`) ab. Jeder Eintrag nennt Testdateimuster
und Build-Fehlermuster, weil ohne sie eine Testdatei mutiert und ein Build-Fehler als
getöteter Mutant gezählt würde, was der eine Fehler ist, den ein Qualitätsanspruch nie
machen darf.

### Der Sprachkatalog

Die Vorgabe ist keine Go-Liste mehr, sondern eine Datei: `internal/verify/claimtypes/languages.yaml`,
per `//go:embed` in das Binary gebacken. Sie ist die unterste Schicht. Darüber liegt der
Katalog des Operators, darüber die Projektdatei:

```
Vorgaben (eingebettet)  ->  <Datenverzeichnis>/verify-languages.yaml  ->  <Repo>/.yesmem/verify.yaml
```

Das Datenverzeichnis ist dasselbe, in dem die Datenbank liegt (Vorgabe `~/.claude/yesmem`,
abgeleitet aus dem Home, nicht aus dem Repository). `yesmem verify-claims` nennt den Pfad,
wenn `--init` nichts erkennt.

Eine neue Sprache braucht damit **keine Code-Änderung und kein Release**. Der Katalog
hat das Format der Projektdatei, plus ein Erkennungsfeld:

```yaml
languages:
  - name: rust
    detect:
      files: [Cargo.toml]
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test --offline
    build_error_patterns: ["(?m)^error\\[E\\d+\\]"]
    requires: [cargo]
    sandbox_readonly: ["{toolenv:CARGO_HOME}"]
    sandbox_cache: "{base}/cargo-target"
    sandbox_env:
      CARGO_TARGET_DIR: "{cache}"
```

`detect` ist die deklarative Erkennung, mit der `--init` arbeitet:

- `files` — das Manifest der Sprache; existiert eine dieser Dateien, ist der Eintrag ein
  Kandidat.
- `require_files` — muss zusätzlich vorhanden sein, sonst schlägt `--init` den Befehl
  nicht vor und nennt die fehlende Datei (PHP: `vendor/bin/phpunit`).
- `require_json_key` — ein Schlüssel in einem JSON-Manifest, der einen echten Wert tragen
  muss; `placeholders` nennt die Werte, die keine Suite sind (npm schreibt
  `"no test specified"` in jede neue `package.json`, und der Befehl endet damit per
  Konstruktion rot).

Was nicht deklarativ geht, ist kein Sprachname im Code: `files`/`require_files`/
`require_json_key` sind die drei Prüftypen, und ein weiterer wäre ein benannter, getesteter
Typ, kein Sonderfall für `php`.

Die Regeln der Zusammenführung sind dieselben wie für die Projektdatei: ein Feld, das der
Eintrag nennt, ersetzt das darunter; ein Feld, das er nicht nennt, bleibt; ein Name, den
die Vorgabe nicht kennt, wird angehängt. Zwei Einträge mit demselben Namen sind dieselbe
Sprache, kein Override: ihre Felder werden in Dateireihenfolge angewandt, der spätere Wert
steht. Ein zweiter Eintrag ersetzt also nicht den ersten, sondern ergänzt ihn — wer einen
Befehl ersetzen will, ändert den Eintrag.

Drei Regeln hängen daran, und alle drei sind Konsequenzen der Reichweite: der Katalog gilt
für **jedes** Repository der Maschine.

- Eine **neue** Sprache muss `test_file_patterns` und `build_error_patterns` mitbringen.
  Ohne das erste wird jede Datei zur Produktionszeile und eine Testdatei mutiert; ohne das
  zweite zählt ein Build-Fehler als getöteter Mutant. Beides ist der eine Fehler, den ein
  Qualitätsanspruch nie machen darf, deshalb wird der Eintrag mit Namensnennung
  übersprungen statt halb angewandt. Ein Eintrag, der eine *bekannte* Sprache ergänzt, darf
  Felder weglassen: die Vorgabe füllt sie.
- Ein Eintrag, der greift, steht **im Bericht**: „the language catalog adds the language
  rust" bzw. „overrides the language go". Zwei Läufe über denselben Commit dürfen sich nicht
  unterscheiden, ohne dass das Urteil sagt, warum. Der Befund ändert weder Exit-Code noch
  Entscheidung und zählt nicht als bewiesener Anspruch.
- `sandbox_env` wird **als ganzes Feld** ersetzt, nicht schlüsselweise. Wer für Go nur
  `GOPRIVATE` ergänzen will, wiederholt `GOMODCACHE`, `GOCACHE`, `TMPDIR`, `GOFLAGS` und
  `CGO_ENABLED` — sonst verliert der Lauf den Modulcache und jedes Go-Urteil wird zur
  Umgebungslücke. Dasselbe gilt für `sandbox_readonly` und `requires`.

Jeder Eintrag wird für sich gelesen (damit ein Fehler nur seinen Eintrag kostet), also
muss ein YAML-Anker im selben Eintrag stehen; die Projektdatei liest das ganze Dokument und
löst einen Anker aus dem Nachbareintrag auf.

Der Katalog deklariert `languages` und sonst nichts. Ein Schlüssel aus der Projektdatei
(etwa `diff_base`) ist dort ein Fehler, der die Datei verwirft und genannt wird: er wäre
eine Einstellung, die der Katalog nie anwendet.

Die Vertrauensgrenze ist die Herkunft der Datei:

- Der **Operatorkatalog** ist Operatorzustand. Ein kaputter Eintrag kostet diesen Eintrag,
  nicht das Gate: er wird als Befund `catalog` mit Datei und Eintragsnamen gemeldet, die
  anderen Einträge gelten weiter, und das Urteil des Laufs ändert sich nicht. Ein *gültiger*
  Eintrag ändert das Urteil sehr wohl — genau dafür ist er da; er steht dann als eigener
  Befund im Bericht.
- Die **Projektdatei** ist repository-kontrolliert. Sie bleibt streng: ein Schemafehler
  blockt den ganzen Lauf als Defekt, und `detect`/`propose_only` sind dort abgewiesen —
  Erkennung ist nicht die Sache des Repositories, das beurteilt wird.

`node` steht als `propose_only: true` im Katalog: ein Projekt, das nie eine JS-Suite
verlangt hat, bekommt keine, nur weil es eine `.ts`-Datei ändert. Ein Projekt, das node
will, nennt den Eintrag in seiner Datei und damit auch `source_extensions` — die Vorgabe
füllt sie nicht nach, weil ein Eintrag ohne Erweiterungen keine Datei abdeckt. Früher war
dieselbe Regel im Code (`nodeLanguage()`), jetzt ist sie ein Feld.

### Ein Profil belegen: `--init` und `--prove`

`yesmem verify-claims --init` erkennt den Stack aus dem Katalog, führt den vorgeschlagenen
Testbefehl **einmal** in der Verifier-Sandbox aus und schreibt `.yesmem/verify.yaml` nur,
wenn dieser Lauf grün und eingesperrt war. Ein Lauf, der nicht gestartet ist oder außerhalb
der Sandbox bestand, ist eine Umgebungslücke und schreibt nichts; ein roter Lauf schreibt
nichts und nennt den Exit-Code sowie die letzten Zeilen der Ausgabe. Die Klasse steht in
der Ausgabe (`environment gap` gegen den roten Lauf), damit niemand einen Umgebungsfehler
für einen kaputten Befehl hält.

`yesmem verify-claims --prove` ist der Beleg für ein Profil, das schon existiert:
`.yesmem/verify.yaml` nennt den Befehl (etwa weil die Sprache im Katalog fehlt oder das
Projekt einen engeren Befehl braucht), `--prove` führt genau diesen Befehl einmal aus und
schreibt nichts. Exit 0 heißt grün und eingesperrt; alles andere heißt: Profil nicht
committen. `--init` schreibt, `--prove` belegt — beide zusammen sind ein Aufruffehler.

Beide Male gilt die Erlaubnis, die auch das Gate gibt: der Befehl des Katalogs bzw. des
Profils steht neben der Allowlist, und die Escape-Regeln gelten unverändert. Ein Runner, den
die Allowlist nicht kennt (`mix test`, `gradlew test`, `uv run pytest`), ist damit belegbar,
sobald er im Profil steht — sonst könnte ein Loop genau das Profil nicht belegen, für das er
`--prove` aufruft.

`--prove` liest den **Arbeitsbaum**, und das ist Absicht: belegt wird die Datei, die man
committen will, nicht eine ältere Fassung aus der Historie. Es entsteht dabei kein Urteil,
das später zitiert würde — geschrieben wird nichts, und das Gate prüft beim DONE weiterhin,
dass Arbeitsbaum und Commit übereinstimmen. Wer `--prove` in einem fremden Repository
aufruft, führt dessen Befehl aus; begrenzt ist das durch die Sandbox (kein Netz, ausgeblendetes
Home, Wegwerf-Checkout von HEAD), nicht durch die Herkunft aus der Historie.

### Das Lauf-Budget

Ein Lauf hat ein Zeitbudget, und ein Befehl darin hat sein eigenes. Beide waren
ineinander verschachtelt falsch: das Lauf-Budget lag bei fünf Minuten, der einzelne
Befehl durfte fünfzehn laufen — eine Suite, die kalt kompiliert, lief damit in ein
`limit`, obwohl ihr Befehl noch gar nicht zu Ende sein musste.

Die Zahlen liegen jetzt an einer Stelle (`internal/verify/verify.go`): `DefaultBudget`
sind 20 Minuten für den ganzen Lauf, `MaxBudget` 45 Minuten als Obergrenze. Ein Test
hält die Invariante fest, dass das Lauf-Budget größer ist als der Befehls-Timeout
(`engine.DefaultTestTimeout`, 15 Minuten): eine kalte Suite passt in einen Lauf.

Drei Stellen setzen es:

- `done_verify.budget` in `config.yaml` ist der globale Default (Vorgabe 20m, von der
  Migration in bestehende Configs geschrieben).
- `done_verify.max_budget` ist die Obergrenze (Vorgabe 45m). Die Projektdatei ist
  repository-kontrolliert; sie darf um mehr Zeit bitten, aber nicht unbegrenzt.
- `budget: 30m` in `.yesmem/verify.yaml` ist die Erklärung eines Projekts für seinen
  eigenen Lauf. Gelesen wird sie aus dem Commit — wie `diff_base`, damit eine
  uncommittete Änderung nicht den Lauf verlängert. Wirksam ist
  `min(Projekt, Obergrenze)`, sonst der globale Default.

`--init` und `--prove` nutzen dasselbe Budget: `--prove` das erklärte des Projekts
(gekappt), `--init` den Default, weil es noch keine Projektdatei gibt.

Ein erschöpftes Budget ist die Klasse `limit` und keine Widerlegung, und die Meldung
nennt das wirksame Budget mit dem Ort, an dem man es erhöht.

### Die Klasse `profile_missing`

Deckt kein Sprachprofil die geänderten Dateien ab, ist das kein Defekt des Berichts:
der Bericht sagt die Wahrheit über das, was sich geändert hat, und es fehlt die eine
Zeile, die dem Verifier die Sprache nennt. Genau das sagt die Klasse, und sie nennt
Datei und Endung:

```
no language profile covers: src/lib.rs (.rs); there is nothing to measure.
Add the language to the language catalog or to .yesmem/verify.yaml and prove it with
`yesmem verify-claims --prove`
```

Sie zählt **nicht** als eine der drei Blocked-Runden, die ein falscher Bericht
verdient: der Agent hat keinen Fehler gemacht, er hat einen Eintrag hinzuzufügen. Eine
eigene, ebenfalls begrenzte Zählung hält die Schleife trotzdem endlich. Nach drei
Runden `profile_missing` geht der Fall an den Orchestrator — dann sind die drei Stufen
gelaufen.

Die Stufen, die der Agent geht (und die in der Gate-Meldung stehen):

1. Kennt der Katalog die Sprache und liegt ihr Manifest im Projekt: `yesmem
   verify-claims --init` belegt den Befehl in der Sandbox und schreibt die Projektdatei
   nur bei grünem Lauf — committen, DONE erneut.
2. Kennt der Katalog sie nicht: ein Profil im Katalogformat aus dem Projekt ableiten
   (Makefile-Target, Skripte, README, Testdateien), mit `yesmem verify-claims --prove`
   belegen und bei grünem Lauf committen.
3. Ist kein Befehl ableitbar, gibt es mehrere plausible Kandidaten, oder scheitert
   `--prove` an der Umgebung: den Orchestrator mit den Kandidaten fragen und warten.
   Das Gate wartet ohne Strafzählung.

Sind die geänderten Dateien gar kein Code (Dokumentation, Daten, ein Manifest), sagt die
Meldung das als zweiten Weg: der Qualitätsmarker hat dort nichts zu messen, und der
Bericht lässt ihn weg — statt eine Sprache zu erfinden. Geschrieben wird der
Operatorkatalog vom Verifier nie; er ist Operatorzustand.

### Die Basis eines Umfangs
`diff_scope` und `changed_lines` halten den festgelegten Commit gegen die Dateien seit
einer Basisrevision. Diese Basis ist für das Urteil entscheidend: liegt sie zu weit
zurück, zieht der Diff eine ganze Historie mit, und jede fremde Datei darin liest sich als
„geändert, aber nicht geplant“.

Ohne Angabe nimmt der Verifier den nächsten Vorfahren, den HEAD mit irgendeinem Branch des
Repositories teilt — nicht den ersten Ref-Namen, der sich auflösen lässt. Der Branch unter
Prüfung ist dabei ausgenommen, weil seine eigene Remote-Kopie immer näher liegt als die
Linie, von der er abgezweigt ist. Damit hängt die Wahl nicht davon ab, ob ein Cache-Ref wie
`origin/HEAD` gerade existiert, und nicht von der Reihenfolge der Namen.

Trägt ein Repository seine Hauptlinie unter einem Namen, den keine Konvention kennt, sagt
es das einmal im Profil:

```yaml
diff_base: integration
languages:
  - name: php
    test_command: ./vendor/bin/phpunit
```

Die Angabe wird aus den Bytes des Commits gelesen, nie aus dem Bericht: der, der beurteilt
wird, wählt seine Basis nicht selbst. Ein Bericht, der `--base` mitgibt, bleibt beim
Yesloop-Profil abgewiesen.

Bleibt die Basis trotzdem weit hinter dem Fork-Punkt, sagt das Urteil es: es nennt die
Zahl der Dateien im Diff, die Zahl der geplanten und den Schlüssel `diff_base`. Der Befund
bleibt dabei eine Widerlegung — ein zu weiter Diff ist kein Freispruch.

### Das Gate prüft selbst

Das DONE-Gate liest kein Urteil, das der Agent behauptet, und seit dem 19.11.2026 verlangt es auch keines
mehr, das der Agent in seinem eigenen Zug erzeugt. Findet es für den Stand, den es gerade vor sich hat,
kein gültiges Urteil, läuft `verify-claims` selbst — im Daemon, mit demselben Profil und derselben Policy,
die der Agent benutzt hätte.

Der Grund ist eine Klasse von Blockaden: das Urteil war an sechs Werte gebunden, darunter der
**Berichtstext** und die **Plan-Revision**. Beide ändern sich, während der Agent auf das Urteil wartet —
er schreibt seinen Bericht fort, er schließt einen Plan-Schritt. Jede dieser Zeilen warf das eben
gewonnene Urteil weg, und drei solche Runden enden in der Eskalation, die den Agenten dauerhaft pausiert.
Genau das traf am 19.11.2026 jeden festsitzenden ccm19-Loop.

Gebunden bleibt, was die Prüfung tatsächlich beurteilt: Commit, Arbeitsbaum, Branch. Dazu die Sitzung,
die den Bericht geschrieben hat. Ein Berichtstext-Wechsel ist kein Grund mehr zu blocken, sondern der
Anlass, den Stand neu zu prüfen.

Begrenzt ist es trotzdem: höchstens **ein** Selbstlauf pro Berichts-Stand. Ein Lauf, der scheitert,
scheitert beim nächsten Tick nicht erneut — dann ist es ein echter Defekt und die Eskalation richtig.

### Der Testbefehl des Projekts

Ein Projekt, dessen Suite kein eingebauter Eintrag kennt, sagt es selbst: steht unter
`.yesmem/verify.yaml` ein `test_command`, ist genau dieser Befehl für `tests_green` und
`tests_exit` zugelassen, und genau der `coverage_command` für `coverage_delta`. Exakt
heißt Token für Token: `make integration` erlaubt nicht `make integration --all`, und
gemustert wird nichts.

Ausnahme ist ein Eintrag, der als letztes Token `*` trägt. Er steht für die Argumente,
die ein einzelner Lauf mitbringt, und für keine:

```yaml
languages:
  - name: playwright
    test_command: node node_modules/@playwright/test/cli.js test *
```

Damit ist jeder Spec-Lauf zulässig, das Werkzeug bleibt aber das genannte: ein anderer
Pfad, ein anderes Unterkommando oder ein anderes Programm wird weiter abgewiesen. Ohne
diesen Platzhalter wäre ein Runner, der sein Ziel im Aufruf nennt — eine Spec-Datei, ein
Testname —, dauerhaft unverifizierbar, gleichgültig wie sorgfältig das Profil geschrieben
ist.

Alles andere bleibt so streng wie ohne Profil, und ein Repository ohne Profil verhält
sich unverändert.

Die Erlaubnis stammt aus den Bytes des Commits, nicht aus der Datei daneben. Ein Profil,
das nur im Arbeitsbaum liegt, vergibt kein Kommando: sonst könnte der, der beurteilt
wird, sein eigenes Ausführungsrecht schreiben. Ein Eintrag, den die Allowlist ohnehin
schon zulässt, braucht diese Herkunft nicht, weil er nichts weitet.

Ein Profil steht heute im Code (`profiles` in `internal/verify/verify.go`), nicht in
`config.yaml`. Es nennt die Anspruchsklassen; die Sprachdaten kommen aus dem Katalog und
gelten für jeden Bericht: ein Qualitätsmarker ist ein Anspruch über den Code, nicht über
das Profil. Ein Bericht ohne Profil wird deshalb genauso geprüft.

## Die ehrliche Grenze

Der Verifier misst Behauptungen, nicht Absicht.

- Mutation und Coverage messen die Empfindlichkeit gegen Änderungen, nicht die
  Korrektheit der Anforderung. Eine testblinde Suite fällt auf, eine falsch
  spezifizierte nicht: decken die Tests eine falsche Regel ab, ist Coverage voll und
  jeder Mutant stirbt, und der Bericht ist trotzdem über die falsche Sache.
- Ein grüner Lauf mit vollem Coverage heißt: die Zeilen laufen und reagieren auf eine
  Änderung. Es heißt nicht, dass sie das Richtige tun.
- Die Außenwelt bleibt draußen. Ein `[DEPLOY:]` ist strukturell unbeweisbar, und eine
  Evidenz-ID belegt, dass ein Subagent gelaufen ist, nicht was er gefunden hat.
- Stil, Lesbarkeit, Architektur und Absicht sind kein Gegenstand. Wer das prüfen will,
  braucht den Cold Review, nicht den Verifier.
- Grenzen der Größe: höchstens 256 Ansprüche je Bericht, höchstens 4 MiB Berichtstext,
  ein Budget je Lauf (`DefaultBudget` 20 Minuten, `done_verify.budget` als globaler Wert,
  `budget:` in `.yesmem/verify.yaml` je Projekt, gekappt an `done_verify.max_budget`).
  Ein überschrittenes Budget ist die Klasse `limit` und keine Widerlegung.
- Ein Befund ohne Befehl ist keine Anweisung. Wo ein Anspruchstyp keinen Befehl setzt,
  sagt die Meldung den Befund und sonst nichts.

## Wo das Gate ihn benutzt

Das DONE-Gate (`internal/daemon/done_gate_verify.go`) startet seit dem Umbau keine Prüfung
mehr. Jede `verify_claims`-Operation (RPC, MCP und CLI sind dieselbe Operation) legt ihr
Urteil unter einem Schlüssel ab, und das Gate liest diesen Schlüssel beim DONE:
Berichtstext, HEAD, Branch, der Stand des Arbeitsbaums (uncommittete Reste), Plan-Revision
und die Session, gegen die die Evidenz geprüft wurde. Was das Gate dabei tut:

- Ein frisches angenommenes Urteil gibt den Agenten frei (`DONE-VERIFIED`), ohne Lauf und
  ohne Checkout. Die Freigabe nennt die Herkunft (`Vorab-Prüfung`, `nichts neu
  gerechnet`), damit niemand einen zweiten Lauf annimmt.
- Ein frisches abgelehntes Urteil blockt mit den Befunden des Laufs. Die Befunde sind die
  des Laufs: das Gate rechnet nichts nach.
- Fehlt ein Urteil oder ist es veraltet, blockt das Gate sofort als Defekt und druckt den
  vollständigen `yesmem verify-claims`-Befehl. Der Grund der Veraltung steht dabei: Text
  geändert, HEAD gewandert, Branch gewechselt, uncommittete Reste aufgetaucht, Plan
  geändert, Session gewechselt.
- Ein Urteil, das unter einem schwächeren Regelsatz entstand (etwa ohne
  `--profile yesloop-done`), wird mit dem Grund abgelehnt: ein leeres Profil prüft
  weniger Klassen und beweist damit weniger.
- Läuft die Vorab-Prüfung noch, während der DONE eintrifft, hält das Gate den Agenten auf
  `DONE-PENDING-VERIFY` mit dem festen Wartetext und entscheidet beim nächsten Tick.

Ein Abschnitt, der fehlt oder keinen einzigen Claim hergibt, wird weiterhin vor jedem
Nachschlagen als Defekt geblockt: das Gate druckt das Sieben-Zeilen-Muster und den Befehl,
weil ein Lauf nur dasselbe Urteil kosten würde. Der Eskalationszähler bleibt: drei
Blockungen desselben Versuchs gehen an den Orchestrator, der Agent wartet.

Das Urteil liegt im Speicher des Daemons. Ein Neustart zwischen Prüfung und DONE verwirft
es, und der Agent muss die Vorab-Prüfung wiederholen. Das ist die sichere Richtung: ein
fehlendes Urteil blockt, es gibt nie versehentlich frei. Die Blockung zählt dabei wie jede
andere in den Eskalationszähler, weil der Zähler den Versuch sieht, nicht die Ursache; drei
Neustarts in einem Versuch bringen den Fall zum Orchestrator.

## Siehe auch

- [YesLoop](yesloop.md): das Gate, das diesen Verifier benutzt, und seine Meldungen
- [Developer Tools](developer-tools.md): der Code-Navigations- und Guard-Teil des Plugins
- [MCP Tools Reference](../mcp-tools-reference.md)
