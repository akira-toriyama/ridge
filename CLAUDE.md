# ridge — Claude Code のためのこの repo の慣習

用語の正本は [glossary.md](glossary.md)（用語の追加や改名は、コードの変更と同じ PR でする）。この repo が
何かは [README.md](README.md) にある。

## この repo の立ち位置（最初に読む）

- **ridge は furrow の CLI/JSON の client である**。furrow の Go package を **import しない**。これは好みではなく、
  [furrow の non-goals](https://github.com/akira-toriyama/furrow/blob/main/docs/non-goals.md) に書かれた
  取り決めである。GUI の兄弟の [vista](https://github.com/akira-toriyama/vista) も同じ契約に従う。
- **ロジックの置き場所は furrow の 1 か所だけ**。「これを ridge に書いたら、vista にも同じものが要るか」で
  迷ったら、代わりに furrow に PR を送る。目安は furrow board の `t-ehk7` にある「誰かが TUI を作ったら、その
  ロジックは重複するか」。ridge は、その目安が予測した 2 つ目の利用者である。**業務ロジックを front-end に
  入れないこと**が、この repo が存在する理由そのものである。
- **task は furrow board に置く**。場所は
  [akira-toriyama/projects](https://github.com/akira-toriyama/projects)。GitHub の issue は使わない。

## Go

- 終える前に `go build ./...` / `go test ./...` が通ることを確かめる。`GOTOOLCHAIN=local`（go.mod の版が正本）。
- 書き方は go-dev skill に従う（薄い main + `internal/`、型付きの exit code、stdlib だけのテスト）。
  配置: `cmd/ridge`（3 行の main）/ `internal/cli`（flag、exit code）/ `internal/board`（純粋な core と
  Provider port）/ `internal/store/{furrowstore,memstore}`（adapter）/ `internal/ui`（TUI の全体）/
  `internal/views`（保存した view のディスク上の語彙と、views.toml の I/O。ridge が書くファイルはこれだけ）。
  filter は furrow の `-q` への素通しで、ridge は query の文法を持たない（memstore の近似の評価器は、-dump と
  テストのためだけにある）。避けられない「綴り」の事実は 3 つある。値の引用符、空白による AND、どの文字が空白か
  （lexer の ASCII の区切り 4 つ。U+3000 と NBSP は区切りではない。引用符の中では値の文字で、外では furrow が
  query を断る。だから query に `strings.Fields` を決して使わない — t-j39t）。この 3 つは、port の隣に
  `board.QTerm` / `QAnd` / `QFields` として置く。入力された query を token の単位で読む 2 つ（normalkeys.go の
  `dropBlockedToken`、addmode.go の `inheritContext`）は `QFields` を通る。ridge が持つ -q の知識の残りは、この
  2 つである（入力された query の「端」は、今も `TrimSpace` で削る。これは lexer より広い — filter.go、views.go、
  `QAnd`）。層の契約の正本は、各 package の先頭の doc comment。
- テストは stdlib だけを使う（testify は使わない）。

## bubbletea v2 の落とし穴（既知。再発見しない）

v1 から多くが変わった。次のどれも、実際に踏んで確かめたものである。

- **`View()` は `tea.View` struct を返す**（v1 は string）。`AltScreen` / `MouseMode` /
  `KeyboardEnhancements` は、`NewProgram` の option ではなく、**フレームごとに宣言し直す field** である。
- **`case tea.KeyPressMsg:` を使う**。`tea.KeyMsg` は press と release の両方に一致する interface なので、
  type switch では `KeyPressMsg` の **後** に置く。そうしないと press を飲み込む。
- **`key.WithKeys("space")`** と書く。`" "` ではない。**コンパイルエラーにはならず、黙って動かなくなる**。
- **`Shift+Space` は素の端末には決して届かない**。Space は **テキストとして** 送られ、テキストは修飾キーを
  運ばない。2 つを区別できるのは、`View.KeyboardEnhancements` に `ReportAllKeysAsEscapeCodes`（Kitty
  protocol）があるときだけである。対応しない端末もあるので、**修飾キーを使う操作には、どれも修飾キーなしの
  別名が要る**（graph なら `S`）。
- **マウス**: `MouseModeCellMotion`（1002+1006）を使う。`AllMotion`（1003）は tmux/mosh の下での対応が悪く、
  drag には要らない。**ボタンは、最後の `MouseClickMsg` から自分で覚えておく**。motion の event でボタンを
  報告しない端末がある。
- **`bubbles/v2` にはマウスの対応がほとんど無い**（viewport の wheel だけ）。list/table には無い。drag と
  hit testing は自作である。
- **`lipgloss/v2` の compositor を使う**: X/Y/**Z** を持つ `Layer` と `Compositor.Hit(x,y)`。ghost、overlay、
  hit testing は標準で備わっている。**`bubblezone` は使わない**（v2 の compositor と共存できないと、作者が
  警告している）。
- `lipgloss` v2 は `AdaptiveColor` を廃止した。`DefaultStyles` の系統は `isDark bool` を取る。

## CJK — board はほとんど日本語

- **幅は必ず `lipgloss.Width`（表示幅）で測る。`len()` は禁止**。task のタイトルは日本語で、依存を持つものの
  表示幅は中央値が 85 セル、p90 が 141 である（2026-09-03）。1 文字が 2 セルを使うので、`len()` は必ず枠を
  壊す。
- byte で切り詰めることも決してしない（`ansi.Truncate` などを使う）。
- **折り返しには `wrapLines`（card.go）を使い、`Style.Width()` / `ansi.Wrap` は決して使わない**。後の 2 つは
  空白でしか折り返さず、日本語には空白が無い。66 セルの連なりが丸ごと次の行に送られ、73 セルのうち 11 しか
  使われなかったことがある（t-x8vb）。`wrapLines` は、空白の後か、幅の広い grapheme の隣で折り返す。ただし、
  閉じる記号の前と、開く括弧の後では折り返さない（禁則。単独の `。` が peek の本文の行頭に来たことがある
  — t-wgrj）。この例外が決めるのは、折り返せる位置である。折り返せる位置が 1 つも無い連なりは、やはり幅の
  尽きたところで強制的に切る。
- **枠付きの箱を横に並べるときは、必ず複数の幅で `-dump` し、列の揃いを目で見る**。ずれは 1 セルずつ
  積み重なる。狭い画面では見えず、広い画面で現れる。

## 描画と配置

- **配置と hit testing は、同じ測定から作る**（`internal/ui/layout.go`）。card の高さは実際に描画して測るので、
  「絵は正しいのに click が別の場所に当たる」ことを構造で防いでいる。
- **card の高さの cache はフレームをまたいで残り、`recompute()` が捨てる**（measurer。測った数値と、捨てるのを
  忘れたときに何がずれるかは、glossary にある）。
- **広い画面を前提にする**: 対象のディスプレイは 3840×1620。**240 列が下限、400 が目標** で、狭い端末のための
  fallback は書かない。

## 検証（人間が GUI や端末の前にいなくても確かめられるように保つ）

- `-dump` は、TTY なしで 1 フレームを出力する。`-plain` は ANSI を取り除くので、diff が取れる。`-dump -live` は
  fixture の代わりに **本物の store**（cwd の board か `FURROW_DIR`）を描く。使うのは不変条件の確認と目視の
  ためで、golden には決して使わない（読み込みの時間と今日の日付がフレームに入る）。これと `-demo` の併用は
  拒否される。各 view には、開始時の flag で着く（`-table` … `-sweep`。正本は `ridge -h`）。
- **フレームを変える状態は、どれも headless で 1 フレームに作り出せなければならない**（`-demo` /
  `-readonly`）。作り出せない状態は検証の穴である。read-only の警告を消した regression が、すり抜けたことが
  ある。
- **操作の途中の状態は、`-demo` で 1 フレームに固定する**（名前の正本は `ui.DemoNames`。ここに写しを置くと必ず
  古くなる。PR #22 が 3 つの写しを統一した後も、まさにこの行が 8/10 のまま残った）。「drop の目印は出ているか」
  を人間の目に任せない。
- **マウスは、合成した SGR の byte を `tea.WithInput` に流して動かせる**（`\x1b[<0;X;YM` が press /
  `\x1b[<32;X;Ym` が移動 / `\x1b[<0;X;Ym` が release）。本物の Program を動かす end-to-end のテストは、これを
  使う。
- UI を足した後は、**複数の幅で `-dump` を実行し、フレームを目で確かめる**（上の CJK の列の揃いのため）。

## merge 前の gate（2026-08-10 のセッションの劣化の再発防止 — t-xmry）

- **lint とテストは `scripts/check.sh` を通して実行する**。これは CI（hub の go-ci reusable）の手元の写しで
  ある。linter の一覧は byte 単位で同一で、意図した差は script の先頭に名指してある。素の `golangci-lint run` は
  既定の set しか見ないので、同じ種類の、CI でだけ出る revive の指摘を 2 度通してしまった（PR #8、#10）。linter の
  一覧が変わったら、CI のログと照らして byte 単位で同一に保つ。
- lint だけを見るなら `sh scripts/lint.sh`。golangci-lint は、初回に `go install` で `~/.cache/ridge` の下に作り、
  PATH のものは使わない。版は `build.yml` の `golangci-lint-version` の行だけに書く。CI も同じ行を使う。
- **pre-push hook が check.sh を強制する**。clone ごとに 1 回:
  `git config core.hooksPath scripts/hooks`（`git push --no-verify` は緊急時だけ）。commit を送らない push
  （branch を消すだけのものなど）では、何もせずに終わる。
- **実装の PR には、merge の前に、実装した context から独立した review が 1 回要る**（「反証せよ」と明示して
  指示した、別の agent かセッション。検証と review は Opus の側が持つ）。実装した側の自己確認と CI の緑は、
  代わりにならない。PR #5–#9 は自己確認だけで merge され、全体を独立に review し直すことになった（t-74y3）。
  例外: ロジックに触れない docs だけの変更と、数行の機械的な修正。

## commit

gitmoji で書く。形式を（sigil も含めて）暗唱せず、
[docs/commit-convention.md](docs/commit-convention.md) → `glyph.toml` を開く（以前この文書に写した `[!]` だけの
形式は、ずれてしまった）。subject と本文は英語。1 つの変更 = 1 つの PR（squash）。docs は同じ PR で更新する。
