# loccy

Count lines of code in any mix of files, folders and globs.

## Install

```sh
go install github.com/NickGlenn/loccy@latest
```

## Usage

```sh
loccy [flags] [PATH|GLOB...]
```

Each argument can be a file, a folder or a glob:

```sh
loccy main.go                       # one file
loccy src/ tests/                   # folders, searched recursively
loccy 'src/**/*.go' '**/*.ts'       # globs
loccy src/ tests/ 'example/**/*.c'  # any mix
```

- Folders skip hidden files and folders, such as `.git`.
- Globs support `**` to match any number of folders. Quote them so your shell doesn't expand them first.
- Binary files are skipped.
- Files ignored by `.gitignore` or an `-x` pattern are skipped. See [Excluding files](#excluding-files).
- A file matched by more than one argument is counted once.
- An argument that matches nothing is an error.

### Flags

| Flag | Effect |
| --- | --- |
| `-report NAME` | Report to print: `total`, `files`, `ext` (default) or `breakdown` |
| `-no-blank` | Don't count blank lines |
| `-no-comments` | Don't count comment-only lines |
| `-x PATTERN` | Skip files matching a `.gitignore`-style pattern. Repeatable |
| `-gitignore=false` | Don't skip files ignored by `.gitignore` |

`-no-blank` and `-no-comments` apply to every report, so totals always match.

## Excluding files

### Exclude patterns

`-x` takes a pattern written the same way as a `.gitignore` line, matched against paths relative to the current folder:

```sh
loccy -x vendor/ -x node_modules/ .     # skip these folders anywhere
loccy -x '*.gen.go' -x '*.min.js' .     # skip files by name
loccy -x '/build/' .                    # skip only ./build, not src/build
loccy -x 'src/**/testdata/' src/        # skip testdata folders under src
```

### .gitignore

Inside a git repository, files ignored by `.gitignore` are skipped. This includes `.gitignore` files in subfolders, where a deeper file's rules take precedence. Outside a repository, `.gitignore` files have no effect.

Turn it off with `-gitignore=false`, or `gitignore = false` in `loccy.toml`.

loccy reads `.gitignore` files only. It doesn't read `.git/info/exclude` or your global git excludes file.

### Naming a path directly

A file, folder or glob folder you name directly is always counted, even if it's ignored. With `build/` in `.gitignore`:

```sh
loccy .               # skips build/
loccy build/          # counts everything in build/
loccy 'build/**/*.c'  # counts the .c files in build/
```

## Reports

### `ext` (default)

Files and lines per extension, largest first.

```
$ loccy main.go
╭───────┬───────┬───────╮
│ ext   │ files │ lines │
├───────┼───────┼───────┤
│ .go   │     1 │   388 │
│ total │     1 │   388 │
╰───────┴───────┴───────╯
```

### `files`

Lines per file, largest first.

```
$ loccy -report files main.go go.mod
╭─────────┬───────╮
│ file    │ lines │
├─────────┼───────┤
│ main.go │   388 │
│ go.mod  │    24 │
│ total   │   412 │
╰─────────┴───────╯
```

### `breakdown`

Code, comment and blank lines, with percentages.

```
$ loccy -report breakdown main.go
╭─────────┬───────┬────────╮
│ lines   │ count │      % │
├─────────┼───────┼────────┤
│ code    │   322 │  83.0% │
│ comment │    39 │  10.1% │
│ blank   │    27 │   7.0% │
│ total   │   388 │ 100.0% │
╰─────────┴───────┴────────╯
```

### `total`

Just the number, for scripts.

```
$ loccy -report total -no-blank -no-comments main.go
322
```

## loccy.toml

Put a `loccy.toml` in your project so running `loccy` with no arguments does the right thing. loccy reads it from the current folder.

```toml
paths = ["src/", "tests/", "example/**/*.c"]
exclude = ["vendor/", "*.gen.go"]
report = "breakdown"
no_blank = true
no_comments = false
gitignore = true
```

Every key is optional. Flags and path arguments override the file, except `-x`, which adds to `exclude`:

```sh
loccy                       # uses everything in loccy.toml
loccy -report total         # paths from loccy.toml, total report
loccy lib/                  # counts lib/ instead of the configured paths
loccy -no-blank=false       # counts blank lines even though the file says not to
loccy -x tests/             # skips tests/ as well as the configured excludes
```

Unknown keys are an error, so typos don't go unnoticed.

### Examples

Code only, for a Go project:

```toml
paths = ["**/*.go"]
exclude = ["*_test.go", "*.pb.go"]
no_blank = true
no_comments = true
```

A web app, per-file report:

```toml
paths = ["src/**/*.svelte", "src/**/*.ts"]
report = "files"
```

A C library and its tests, split by line type:

```toml
paths = ["include/", "src/", "tests/**/*.c"]
report = "breakdown"
```

## Comment detection

Comment-only lines are detected for common languages, including C, C++, Go, Rust, Java, C#, Swift, Kotlin, JavaScript, TypeScript, Python, Ruby, shell, Lua, SQL, HTML, XML, Svelte, Vue, CSS, YAML and TOML. Files in other languages count every non-blank line as code.

Detection works line by line:

- A line counts as a comment only if it is entirely comment. `x := 1 // note` is code.
- Block comments spanning several lines are handled.
- Comment markers inside strings, such as `"// not a comment"`, are not recognized as strings.
