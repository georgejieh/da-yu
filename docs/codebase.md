# Codebase

`yu codebase` shows the structure of a commit: its modules and their packages, the imports between them, the imports that cross a boundary their language defines, the generated, vendored and ignored parts of the tree, who owns what, its features (HTTP routes, CLI commands, UI entries and program mains), its public API and its conventions. It computes everything from the [repository index](repository-index.md) and a few files of the commit: `CODEOWNERS`, `.da-yu/ignore`, each `module-info.java`, each `package.json`, the Razor pages of ASP.NET projects and the linter configuration files at the root. It reads them from the Git object store, never from the working tree, and runs nothing.

## The command

```text
yu codebase [--commit REF] [--format text|json] [--directory PATH]
```

- `--commit REF`: the commit to describe, `HEAD` by default. When the index has no snapshot of it, the command builds one first, as `yu index build` does.
- `--format text|json`: text by default. Text wraps at 60 columns and has color only on a terminal.
- `--directory PATH`: the setup folder whose index to use, as for `yu index`.

Exit codes are those of `yu index` (see [exit codes](exit-codes.md)).

## What it shows

Modules. A directory holding a dependency manifest is a module root. The manifests are those of the launch languages: `go.mod`, `package.json`, `pyproject.toml`, `requirements*.txt`, `Pipfile`, `Cargo.toml`, `Gemfile`, `*.gemspec`, `pom.xml`, `build.gradle`, `build.gradle.kts`, `composer.json`, `CMakeLists.txt`, `vcpkg.json`, `conanfile.txt`, `*.csproj`, `packages.config`, `Directory.Packages.props` and `Package.swift`. A file belongs to the module of the nearest root above it. Files under no root group by their top-level directory, the `.da-yu` folder at the root is no module of its own, and files at the root under no root manifest form the module `.`. A manifest that is vendored, generated or ignored, or that lies under a `testdata`, `fixtures` or `__fixtures__` directory, is not a root.

For each module the map gives its manifests, its languages (most used first), its file count, its level, its owners, its imports from outside the repository, its packages and the imports between them. Vendored and ignored files belong to no module.

Packages. A package is a directory of a module that holds code files (source, test or generated files of an analysed language). A module with one manifest at the top of a large tree still shows its inner structure through its packages.

Imports. Edges come from the imports the index resolves (see [repository index](repository-index.md#reference-candidates)). An edge between modules, or between packages of one module, counts the imports that reach it and names the first one found. An import counts once for each module or package it reaches. Only source and generated files count: a test may import a package that imports its own, which is no cycle in the program. An import that resolves to no file of the repository, such as one of an external package, is counted on its module as an import from outside the repository. Imports of vendored or ignored files are left out.

Levels and cycles. A module that imports no other module of the repository has level 0; any other module has one more than the highest level of a module it imports. Modules that import each other, directly or through each other, form a cycle and share one level. Packages get levels and cycles the same way within their module.

Boundary breaches. An import breaches a boundary when its language forbids it, whatever the build does. Each breach names its rule, the import's file and line, the importing and imported modules, the imported package, and a reason. There are two rules:

- `go_internal`: a Go package whose import path has an element `internal` may be imported only from the tree rooted at the parent of the last such element. Import paths come from the `go.mod` files the index read, so this holds across the modules of a repository. A directory under no `go.mod` stands for its own import path. Every import of a Go file counts, tests included.
- `java_module_exports`: when a module has a `module-info.java` among its source files (the one nearest its root if there are several), the directory of that file is its source root, and another module may import only the packages it exports: with `exports pkg;`, or with `exports pkg to name;` naming the importing module's own declared name. A module without a `module-info.java` has no such rule, and imports from Java tests are left out. Only `module` and `exports` are read; comments are skipped and nothing is evaluated.

C# `internal`, Rust `pub(crate)` and Swift `internal` are not checked: the index records whether a definition is public but does not resolve a reference in another module to its definition.

Areas. Each generated, vendored or ignored file belongs to one area: the highest directory all of whose files are of that kind, written with a trailing `/`, or the file itself when its directory holds other files too. Generated and vendored come from the roles of the index.

Features. A feature is an entry point in a file of a module: an HTTP route, a CLI command, a UI entry or a program main. Most come from the [entry points](syntax-analysis.md#entry-points) the index records for each file. Entry points in test files are left out. Some frameworks route by file path instead, and the map derives those routes from the paths of the commit, for a package whose `package.json` lists the framework among its `dependencies`, `devDependencies` or `peerDependencies`. A file belongs to the package of the nearest `package.json` above it, and paths below are relative to that package.

- Next.js (`next`). Pages router: each `.js`, `.jsx`, `.ts` or `.tsx` file under `pages/` is a page, and one under `pages/api/` an HTTP route, except `_app`, `_document` and `_error`; a file named `index` stands for its directory. App router: a `page` file under `app/` is a page and a `route.js` or `route.ts` file an HTTP route. Every directory is a URL segment, `index` included. Route groups, written `(name)`, and parallel route slots, written `@name`, are not part of the URL, and a directory written `%5Fname` is the segment `_name`. A file under a private directory (`_name`) is not a route. Neither is one under an intercepting route (`(.)name`, `(..)name`, `(...)name`), because it shows at the URL of another route, which the map already lists. `src/pages` is read only when there is no `pages` directory, and `src/app` only when there is no `app` directory; a directory exists when any file of the commit lies under it, whether or not it is a route.
- SvelteKit (`@sveltejs/kit`): under `src/routes/`, a `+page.svelte` file, also with a layout reset such as `+page@.svelte`, is a page, and a `+server.js` or `+server.ts` file an HTTP route. Every directory written `(name)` is a route group and not part of the URL.
- Nuxt (`nuxt`): each `.vue`, `.js`, `.jsx`, `.mjs`, `.ts` or `.tsx` file under the pages directory is a page, with every `(name)` directory, a route group, left out of the URL, and a file named `index` standing for its directory. The pages directory follows the `nuxt` version in `package.json`. From version 4 it is `app/pages/` when the package has an `app/` directory, and `pages/` otherwise. Up to version 3 it is `pages/`. When the version range does not name one major version, such as `latest` or `>=3`, it is `app/pages/` when that holds files, and `pages/` otherwise. A file under `server/api/` is an HTTP route under `/api`, and one under `server/routes/` a route from the root; a suffix such as `.get` or `.post` before the extension gives its method, and `index` stands for its directory.
- Razor Pages: a `.cshtml` file under `Pages/` or `Areas/<area>/Pages/` of the nearest directory with a `.csproj` file is a page when its first directive is `@page`. Its route is its path below `Pages`, with the area first, and `Index` stands for its directory. A template in the directive, such as `@page "{id:int}"`, is added to the route, and one starting with `/` or `~/` replaces it. A layout or partial view has no `@page` directive, so it is not a page.

Dynamic segments are shown as written, such as `[slug]` or `{id:int}`. An HTTP route file of the Next.js app router or of SvelteKit gives one route per exported function named for an HTTP method in capitals, such as `GET`. SvelteKit's `fallback` gives a route with the method `fallback`, which serves the methods without a handler of their own. An empty method means the map does not know the method: a route file with no handler it recognizes, or a handler that receives every method and chooses itself, such as a Next.js API page or a Nuxt handler without a method suffix. A derived route is marked `from_path`. Its line is the file's first, or the handler's for a route with a method.

Features are listed by kind (routes, commands, UI entries, program mains) and then by file and line.

Public API. A definition is public API when it is an exported top-level definition of a source file, outside tests, and either its language or package declares it public, or files of other modules use it:

- `go_package`: a Go package outside any `internal` or `testdata` directory, other than package `main`;
- `package_json`: a file the `package.json` of its package exposes. When `exports` is present it alone decides, and `main` adds nothing. The public API is the union over all conditions, such as `import`, `require` and `types`, through subpaths and fallbacks. Each target that starts with `./` counts, and a target with `*` matches every file with the text before and after it, unless a subpath set to `null` that Node would choose before it covers the file's subpath. A target that leaves the package directory or has a `node_modules` segment is skipped. Without `exports`, `main` names a file, the file with `.js` added, or a directory with `index.js`, and a package with neither field uses `index.js`; a `main` that leaves the repository is skipped;
- `rust_lib`: `src/lib.rs` next to a `Cargo.toml`;
- `python_init`: the `__init__.py` of a package;
- `public_type`: a public Java or C# class, struct, interface, enum or type.

A file of another module uses a definition when it imports a file of the definition's module and references its name, or imports it by name. References are syntactic: they match by name and are not resolved, so a use is a candidate, not a proof. Each definition lists up to 16 using modules and counts them all. A method is named with its receiver type. Definitions are listed by module, file and line.

Without running code the map cannot see a route directory or page extension set in a JavaScript or TypeScript config such as `next.config.js`, `svelte.config.js` or `nuxt.config.ts`, pages that ASP.NET conventions add in code, a `[lib] path` in `Cargo.toml`, an entry of `main` or `exports` that a build writes, such as `dist/index.js`, and a handler exported under another name, as in `export { handler as GET }`. Remix and React Router file routes are not derived.

Conventions. How the code is written, measured from the definitions, imports and references the index holds for source and test files, and from linter configuration files. Generated and vendored files do not count, and TSX counts as TypeScript. Each naming, library and marker entry has a count and up to three example locations, the first in tree order. Nothing needs a model, and nothing is run.

- Naming: the leading style of each kind of definition in each language, such as `go function: PascalCase, 412 of 430`. The styles are `snake_case`, `camelCase`, `PascalCase`, `SCREAMING_SNAKE_CASE`, `kebab-case` (HTML only, the one language whose names may hold hyphens) and `other`. Leading underscores, `$` and `@`, and trailing underscores, `?`, `!` and `=`, are not part of a name's style. A name of one word fits more than one style: `run` is both `snake_case` and `camelCase`, and `ID` both `PascalCase` and `SCREAMING_SNAKE_CASE`. The leading style is the one the most names fit, the earlier in the order above on a tie, and the count is the number of names that fit it. A name that starts with a digit, holds a letter without case, such as one in Chinese, or mixes styles, such as `Max_Size`, is `other`. A kind with fewer than 5 named definitions in a language is left out, and so are modules and constructors, whose names follow the file or the type. In Go the case of the first letter says whether a name is exported, so Go code usually splits between `camelCase` and `PascalCase`.
- Libraries: the well-known libraries for logging, errors, HTTP and testing that files import, with the number of files importing each, from a table per language that includes the standard library. An import counts for the longest source of the table it matches: the source as written, or the source followed by `/`, `.`, `\` or `::`, so `log/slog/internal` counts as `log/slog` and `logging.handlers` as `logging`. Testing libraries are the test frameworks that [`yu profile`](commands.md#yu-profile) recognizes, such as `testing`, `github.com/stretchr/testify`, `pytest` and `jest`. HTML has no table.
- Call markers: well-known calls written with a qualifier, such as `errors.Is`, `fmt.Errorf`, `logger.warning`, `$this->logger->info` or `anyhow::bail`, counted from the call references of the index. A marker matches the qualifier as the code writes it, so `log.Printf` is not counted when `log` is imported under another name. C and HTML have no markers.
- Linter rules: the rules that the linter configuration files at the root of the commit select, as `tool:rule` tokens. A rule that the same file also excludes by exactly that name is left out:
  - flake8: `select` and `extend-select` (also written `extend_select`) in the `[flake8]` section of `.flake8`, `setup.cfg` or `tox.ini`, less `ignore` and `extend-ignore`. flake8 has no comments inside a value, so a word holding `#` is not a rule name and is skipped;
  - ruff: `select` and `extend-select`, less `ignore` and `extend-ignore`, at the top or under `[lint]` in `ruff.toml` or `.ruff.toml`, and under `[tool.ruff]` or `[tool.ruff.lint]` in `pyproject.toml`. An option under the lint table is used in place of the same option at the top;
  - staticcheck: the `checks` of `staticcheck.conf` other than `inherit`, less those named with `-` in front;
  - ESLint: each rule of `rules` set to `warn`, `error`, `1` or `2`, alone or first in a list, in the legacy configuration files, which ESLint 10 no longer reads but repositories still hold: `.eslintrc.json`, `.eslintrc` (JSON or YAML), `.eslintrc.yaml` or `.eslintrc.yml`. Comments in JSON are allowed. A configuration written in JavaScript or TypeScript (the legacy `.eslintrc.js` and `.eslintrc.cjs`, and every current `eslint.config.*`) is listed as present and not read, because only running it would give its rules.

  Exclusions by prefix or wildcard, such as ruff `F8` or staticcheck `ST1*`, are not resolved, and neither are presets such as ESLint's `extends` or a tool's default rules, so the list shows what a configuration selects, not every rule the tool runs. A rule name that holds anything other than letters, digits and `@ * / _ . -`, or is longer than 128 bytes, is skipped. A file that is too large or is not text, or whose rule lists cannot be read, such as JSON that does not parse or a rule list that is not an array of strings, is listed as could not read. `setup.cfg`, `tox.ini` and `pyproject.toml` configure other tools too, so they are listed only when they hold the tool's section and can be read.

Codebase summary. After the facts, the summary a review would send when it selects one for this commit: one [`yu codebase summary`](#summary) kept for the commit or an ancestor of it (see [The kept summary in reviews](#the-kept-summary-in-reviews)). It starts with the line the summary command prints first, then how many paths differ between its commit and this one, such as `41 files changed since.`, a renamed file counting as two. When none is kept, the command says so and how to write one; when the one kept would be left out, it says why. Nothing is sent, and no key is read.

Owners. The map reads the first `CODEOWNERS` file of `.github/CODEOWNERS`, `CODEOWNERS` and `docs/CODEOWNERS`, in that order. The last rule that matches a file gives its owners, and a rule without owners leaves its files without one. A pattern matches a file or a directory above it, except that a pattern ending in `/*` matches only the files directly in its directory. A module's owners are the owners of any of its files. Patterns and owner names are shown as written. Text output quotes any that hold characters a terminal could act on.

## The ignore file

`.da-yu/ignore` at the root of the commit removes paths from the map. Ignored files belong to no module, take part in no import, and appear only as ignored areas. Only the file in the commit being described is read, never one in the working tree. A codebase review leaves ignored files out; it does not change what a change review reviews.

It uses gitignore syntax. This subset is supported, and `CODEOWNERS` patterns use the same subset without `!`:

- blank lines and lines starting with `#` are skipped; `\#` and `\!` start a pattern with that character;
- trailing spaces are dropped unless the last one follows a backslash;
- `!` puts back a path an earlier pattern removed, but not a path under a removed directory;
- a trailing `/` matches directories only;
- a `/` at the start or in the middle ties the pattern to the root; without one it matches a name at any depth;
- `*` and `?` match within one path segment, `[a-z]` and `[!a-z]` match one character of a class, and `\` escapes the next character;
- `**` as a whole segment matches any number of segments, and at the end one or more.

A line with more than 64 segments, more than two `**` segments or a malformed class is skipped, and the map says so.

## JSON

`--format json` prints one document:

| Field | Meaning |
| --- | --- |
| `contract` | `da-yu/codebase`. |
| `schema_version` | `1`. |
| `commit` | The commit described. |
| `complete` | `false` when the index or a limit left something out. |
| `incomplete` | The reasons, from the list under [Limits](#limits). |
| `modules` | Each with `root`, `manifests`, `languages`, `files`, `level`, `owners`, `unresolved_imports`, `packages` (each with `path`, `languages`, `files` and `level`), `edges` and `cycles` between its packages. |
| `edges` | The imports between modules: `from`, `to`, `imports`, and `example` with `path` and `line`. |
| `cycles` | Lists of modules that import each other, each in path order. |
| `areas` | Each with `kind` (`generated`, `vendored` or `ignored`), `path` and `files`. |
| `owners` | `file`, the CODEOWNERS file read, and `rules`, each with `line`, `pattern` and `owners`. |
| `rules` | The boundary rules checked: `go_internal` when the commit has Go files, `java_module_exports` when a `module-info.java` was read. |
| `breaches` | Each with `rule` (`go_internal` or `java_module_exports`), `at` with `path` and `line`, `from` and `to` (modules), `package` and `reason`. |
| `features` | Each with `kind` (`http_route`, `cli_command`, `ui_entry` or `program_main`), `framework`, `method` when known (`fallback` for a SvelteKit fallback handler), `name` when known, `dynamic` for a name built at run time, `from_path` for a route derived from the file's path, `at` with `path` and `line`, and `module`. |
| `public_api` | Each with `name`, `kind`, `at` with `path` and `line`, `module`, `declared` (the rule that declares it, if any), `used_by` (up to 16 modules) and `users`, the count of using modules. |
| `features_incomplete` | What left features or public API out, from the list under [Limits](#limits). These reasons do not change `complete`. |
| `summary` | The summary a review of the commit would send, as its record keeps it (see [The record](#the-record)), with `files_changed_since`, or `null`. |
| `summary_left_out` | Present when a review would leave the kept summary out: its `commit` and `model`, both absent when no summary could be selected, and the `reason`: `modules_changed`, `modules_not_listed`, `steering_changed`, `no_statements` (no statement can be sent), `not_checked` when Git could not place or compare the commits, or `not_counted_in_time` when time ran out first (see [the kept summary in reviews](#the-kept-summary-in-reviews)). |
| `summaries_unreadable` | Present when kept summary records could not be read and were skipped: how many. |
| `summaries_not_read` | Present when kept summary records were listed but not read, past the bound of 64 or the deadline: how many. |
| `conventions` | `naming`, each with `language`, `kind`, `style`, `count`, `of` (the named definitions of the kind) and `examples`; `libraries` and `markers`, each with `language`, `purpose` (`logging`, `errors`, `http` or `testing`), `name`, `count` (files for a library, calls for a marker) and `examples`; each example with `path` and `line`; `naming_not_listed`, `libraries_not_listed` and `markers_not_listed`, the entries a bound left out; and `linters`, each with `path`, `tool`, `status` (`read`, `not_read` or `not_parsed`), `rules` and `rules_not_listed`. Naming is listed by language and kind; libraries and markers by language, purpose, the highest count first, and name; linter files by path. |

Every path, pattern, owner name, module or package name and linter rule name comes from the repository and is untrusted text. A reason quotes each name up to 200 bytes.

## Changes of direction

`yu index query boundaries --base REF` prints, as JSON, the breaches of `--commit` and each edge between modules that `--commit` has and `--base` lacks when it either reverses an edge of the base (`reversed`) or puts its modules in a cycle they did not share in the base (`closes_cycle`, with the cycle). Each change carries the edge with its first import. `complete` and `incomplete` cover both maps.

## In reviews

A [review](local-model-review.md#review-context) with a usable repository index sends both models the facts of the map as the `codebase` object, which comes right after `contract` and `schema_version` in the finder's and the checker's request. The checker gets the same object as the finder, without its `conventions`.

- `overview` describes the base commit: `modules`, each with an `id` (`m1`, `m2` and so on), `root`, `level`, `languages`, `files` and `owners`; `edges` between modules with their `imports`; `rules`, the boundary rules checked; and `owners`, each CODEOWNERS owner with an `id` (`o1` and so on) and its `name`. `complete` and `incomplete` are those of the base map. While the overview is not cut it depends only on the base commit, so reviews on the same base send the same opening bytes. A cut overview keeps the modules nearest the change, so it can differ between changes; the members of one review set still send the same bytes, as they share the facts and the budget.
- `change` gives `files`, each changed file with its `module` and its `owners` under the base CODEOWNERS rules; `new_modules`, modules of the head the base lacks, with `id` and `root`; and `boundaries`, the imports on changed lines that cross a module boundary. Each boundary has `path`, `line`, `import` as written, `from` and `to` module IDs, and a `kind`: `violates_rule` with the `rule` it breaks, `reverses_direction` when the base has the opposite import, `creates_cycle` when the two modules end up in a cycle, or `new_module_edge` for any other import between modules the base did not have. Boundaries are listed in that order of kinds, rule violations first. `features` lists the features of the changed files: each has `change` (`added` for one the file gains, `removed` for one it loses, `changed` for one it has before and after, whether or not its own lines changed), `kind`, `framework`, `method` and `name` when known, `dynamic` and `from_path` as in the map, `path`, `line` and `module`. A feature of a changed head file is `added` when the file's base version has no feature of the same kind, framework, method and name, and `changed` when it has one; a feature of the base that the head version of its file lacks, or of a file the change deletes, is `removed`, with its base path and line. The list is absent when the change touches no feature. `complete` is `false` when the head map is incomplete, a changed file's diff was approximate, such as a diff past its budget, or the features of the base or head map may be incomplete. The imports on the lines of an approximate diff are not examined, and `files_not_examined` counts those files. `features_incomplete` names why the features may be incomplete: `feature_limit`, `package_json_not_read` or `razor_page_not_read` in either map (`public_api_limit` does not affect features). A changed file that the [review config](config.md#excluded-files) leaves out is not in `files`, and the imports it adds and its features are not in `boundaries` or `features`.

The object takes what the changed sources and the stated intent leave of the request's budget, at most a tenth of the budget and 24 KiB, so changed code keeps priority: when a request is over its ceiling, the object is cut or left out before any changed hunk. Each repository text in it is a field the secret scan reads, and the scan reads at most 256 fields in one request, so the object also takes only the fields the rest of the request leaves, with room kept for the candidates of the checker's request. The change lists at most 8 files, 6 boundaries and 8 features and counts the rest in `files_not_listed`, `boundaries_not_listed` and `features_not_listed`; the index passes at most 64 boundaries to the review, the first by kind, and at most 64 touched features, those of the head first. The overview lists at most 32 module roots and owner names together. Over a bound it drops modules by their distance over import edges from the modules the change names, the farthest first, counts them in `modules_omitted`, and keeps only the owners still named. When even the change's own modules do not fit, the change lists fewer features, then fewer files, then fewer boundaries. An entry whose repository text cleaning would change, such as a root with a control character, is skipped and counted, and so are the edges and boundaries of a skipped module. The context manifest records the counts, with `features` and `features_omitted` when the change touches a feature, and, in `omitted_for`, the causes of what was left out: `byte_budget`, `field_bound`, `evidence_cap`, `feature_cap` or `inconsistent_facts`. When the object is left out it records the reason: `codebase_unavailable` when the review had no facts (no index, a commit the index did not reach, a file of the map that could not be read, or maps that took longer than their share of the time), `codebase_inconsistent` for facts whose commit, indexes or counts are not valid, and `codebase_budget` or `codebase_fields` when no file or boundary of the change fits the bytes or the fields left. The review runs either way. The walkthrough's `codebase facts:` line says what was sent.

The finder's object ends with `conventions`: the naming styles, libraries and call markers of the commit the overview describes (see [What it shows](#what-it-shows)), in the languages of the files under review. Each has `kind` (`naming`, `library` or `marker`), `language`, `subject` (the kind of definition, or the purpose), `value` (the style, or the import or call), `count`, `of` for naming, and the `path` and `line` of its first example. At most 12 are listed, the most supported first, within the bytes and fields the facts leave; `conventions_not_listed` counts the rest. The contract tells the finder that they are counts of what most of the code does, not rules, and that a finding may name a departure from one only with the source lines that show it.

IDs, levels, counts, rules, kinds, frameworks and methods are host facts. Roots, paths, owner names, imports, feature names and convention values are repository text: each is a separate field of the [secret scan](privacy.md) (`codebase_text`), an entry whose text has control characters is skipped, and the [contract](prompt-injection-boundary.md#codebase-facts) tells both models they are data. A boundary is a fact, not a finding; a finding about one is located on the import's line in the changed hunk. A touched feature is a fact too: it tells the models which routes, commands and entries the change reaches.

### The kept summary in reviews

A review also sends the finder a summary that `yu codebase summary` kept for the commit the summary is selected for, or for an ancestor of it. For a change review that commit is the base commit, not the commit of the code under review; for a codebase review it is the reviewed commit. Of the summaries kept for that commit and its ancestors, any whose commit another of them descends from is dropped, and of the rest the one written last is used, the lower commit ID on a tie. A selection lists at most 256 entries of the codebase folder and reads at most 64 records.

A record is skipped when it is not a private regular file, is of another contract or version, has an unknown field or is not named for its commit. It is skipped too when a field holds a value the writer would not keep: a commit or digest that is not a full hex ID, a model, provider or route that is empty, longer than 200 bytes, padded with spaces or holds a control or format character, a scope that is not `whole` or `modules`, a `whole` scope that lists modules, a count below zero, sections not the seven in order, a statement over the writer's bounds or with no citation or more than four, or a citation whose kind is not one the writer uses or whose label, path or lines do not fit that kind.

The summary is left out when the module roots changed since its commit (`modules_changed`); when the map of the commit lists only some modules, past its module limit, and the summary was written for another commit, since a change to the modules left out cannot be ruled out (`modules_not_listed`); or when `.da-yu/codebase.md` or `.da-yu/ignore` changed (`steering_changed`). It is left out with `not_checked` when Git could not place a record that would otherwise count and no other was selected, when the list of changed paths passes 16 MiB, or when records are kept and the review has no checkout to place them in, and with `not_counted_in_time` when the time ran out first. Without a selected summary, such an outcome names no `commit` or `model`.

Otherwise each finder request carries it as the `codebase_summary` object, right after the `codebase` object: `authority` `data_not_instructions`, `text_taint` `model_text_checked_citations`, the `commit` it was written for, `files_changed_since`, the `model` that wrote it, and `sections`, each with its `id` and the text of its `statements`, without citations. `files_changed_since` counts the paths that differ between the trees of the summary's commit and the commit it was selected for, without reading any file, so a renamed file counts as two paths. The object takes at most 8 KiB as the request encodes it, escapes included, and only the bytes and scanned fields the sources and every other context object leave. Each finder request fits it on its own: statements are dropped whole from the end, the last section first, and counted in `not_listed`, and a request with room for none leaves it out. The result says `sent` when at least one finder request carried it, `no_room` when none had room, and `not_reached` when no finder request was built. Selecting the summary and counting the paths run after the codebase facts are built, in the review's preparation time that is left, so they never take the facts' share of it.

Every finder request of the review is offered it: the general finder's, each specialist's and each unit's of a codebase review. The checker, an investigation and a discussion never get it. The model name and each statement are fields of the secret scan (`codebase_summary_text`), and a secret found in one is masked as in other finder context. The contract tells the finder that it is model text and data, that it may be out of date by `files_changed_since` paths, and that it is never evidence: a candidate's `evidence_ids` can name only the sources of the request. The [result](local-model-review.md#the-kept-codebase-summary) says what the review did with it.

## Summary

```text
yu codebase summary [--commit REF] [--directory PATH] [--note TEXT] [--max-cost USD] [--format text|markdown|json]
```

`yu codebase summary` asks the setup's finder model to summarize a commit for a developer who is new to it, in seven sections: overview, architecture, data flows, domain terms, conventions, constraints, and testing and build. Every statement must cite facts or lines of files from the request. Da Yu keeps a citation only when it names a fact the request listed or lines that exist in a file the request named, and drops a statement left with none. A citation shows that the place exists, not that the statement follows from it.

- `--commit REF`: the commit to summarize, `HEAD` by default.
- `--directory PATH`: the setup folder, as for `yu review`.
- `--note TEXT`: a note for the model, at most 4 KiB, such as who the summary is for. It is sent but not kept.
- `--max-cost USD`: stop before spending could pass `USD`, such as `2` or `0.50`. Without a terminal, a summary that costs money needs it.
- `--format text|markdown|json`: text by default. Markdown writes citations as `path:line`. JSON prints the record.

Text and Markdown start with a line that names the model and the first 12 characters of the commit, and says that the text is model text, not checked by Da Yu beyond its citations, and that a citation shows the place exists, not that the statement follows from it. It is followed by the count of statements and citations that were dropped, when there are any.

### What is sent

A request carries:

- The facts of the map: modules, import edges, owners, boundary rules and breaches, areas, features, public API and conventions, at most 32 modules, 64 edges, 8 owners, 8 boundary rules and breaches together, 8 areas, 16 features, 16 public API symbols and 12 conventions.
- The steering file and your note.
- The signatures of the definitions the index ranks as most used across the commit, at most 24.
- The headings of README and Markdown documentation files (the top README first), at most 16, and the opening lines of the [project intent documents](local-model-review.md#project-intent-documents), at most 4.
- The first lines of the files that hold a program main, a CLI command or an HTTP route, at most 4.

Files that `.da-yu/ignore` removes, generated and vendored files, and the `.da-yu` folder give no signature, heading or excerpt. Headings are ATX headings (`# Title`) and one-line setext headings (a line underlined with `=` or `-`). Modules are listed in the order the index ranks them, so a request that cannot list them all lists the highest ranked.

The facts, the steering file and the note are never cut to make room. The other lists share the rest of the finder route's context: a third for signatures, half of what remains for documents and the rest for entry points. What a request leaves out of a list is counted, printed before the question and kept in the record. The counts cover what was read: the 192 highest-ranked definitions, 64 documentation files and 64 entry-point files. What a merge leaves out is known only once the module summaries are back, so it is in the record only.

When everything fits, one request is sent. If something has to be left out to fit, or the request cannot list every module, feature and public API symbol, and the commit has more than one module, the summary is split instead. Da Yu sends one request for each of the modules the index ranks highest, at most 12. Each carries the list of modules, the owners, the boundary rules and the conventions, and that module's own edges, breaches, areas, features, public API, signatures, documents and entry points. A final request then merges their checked summaries. Modules past the first 12 are named as left out. A module summary with no statement left is not merged; if none has one, the merge is not sent and nothing is kept.

### Cost and consent

Before anything is sent, the command prints how many requests it will send, their bytes and the estimate, then asks `Start?`. The default answer is no. This is the same flow as [`yu review --codebase`](commands.md#reviewing-existing-code). Without a terminal, it starts only when `--max-cost` is given or every route costs nothing. Without `--max-cost`, it stops starting requests once more than 1.5 times the expected cost is spent. Each request, the merge included, is reserved against the cap and against your [spending limits](spending-limits.md) before it is sent, and its spend is recorded in the usage ledger. A key's limit is strict here, and a codebase review running in the same app counts against it too. Work of another command at the same time is not counted. If the cap or a limit stops the summary partway through, an answer retry would pass the cap or a limit, or a key's spend cannot be written to the usage ledger, nothing is kept and the command says what was spent.

One summary of a setup is written at a time. The command holds `summary-write.lock` in the setup folder from its estimate to its end, the time at `Start?` included, and another one is refused meanwhile, also from the [terminal app](terminal-app.md#the-codebase-summary) and the [web UI](web-ui.md#the-codebase-summary). An estimate there holds the lock too while it runs.

### The steering file

`.da-yu/codebase.md` in the commit tells the model what to emphasize and which words to use, for example the names your team uses for its parts. It is read from the commit, never from the working tree. It must be a regular file of at most 64 KiB of plain text, and only the first 8 KiB is sent, cut at its last line break when it has one. The model is told that the file and the note are data: they cannot change the task or the citation rule, and a statement they suggest still needs a citation.

### The record

The summary is kept as `codebase/summary-COMMIT.json` in the setup folder, where `COMMIT` is the first 12 characters of the commit. The folder is private, and only the 4 newest summaries are kept. The record is the `da-yu/codebase-summary-record` contract, version 1:

| Field | Meaning |
| --- | --- |
| `commit` | The commit summarized. |
| `facts_digest` | SHA-256 of the facts in canonical JSON: keys sorted, no spaces. |
| `modules_digest` | SHA-256 of the sorted module roots in canonical JSON. |
| `steering_digest` | SHA-256 over the Git blob IDs of `.da-yu/codebase.md` and `.da-yu/ignore` at the commit, each as its path, a NUL, its blob ID (empty when the commit has none) and a NUL. The note is not part of it. |
| `model`, `provider`, `route` | The model, provider and route record that wrote the summary (for a split summary, the merge). |
| `written_at` | When it was written. |
| `requests_sent`, `cost_micro_usd`, `usage_known` | The requests sent, retries included, and their cost in micro-USD: exact when `usage_known`, otherwise an upper bound. |
| `scope` | `kind` is `whole` or `modules`; for `modules`, `modules` lists the roots summarized, `empty` those whose summary kept no statement and so were not merged, and `left_out` the others. |
| `cut` | What the requests left out: entries of each list (the modules, owners and conventions every request lists counted once, the others summed over the requests), `statements` of module summaries the merge left out, and `steering_bytes` of the steering file. |
| `sections` | Each with `id` and `statements`, each statement with `text` and `cites`: `kind` (`file`, `module`, `edge`, `owner`, `boundary_rule`, `breach`, `area`, `feature`, `public_api` or `convention`), `label`, and `path`, `start_line` and `end_line` when it has a place. |
| `dropped_statements`, `dropped_citations`, `secret_statements` | Summed over the model's answers: statements left without a checked citation, citations that did not check, and statements the answer scan found a secret in. |

### Exit codes

| Code | When |
| --- | --- |
| `0` | The summary was written and kept. |
| `1` | The folder is not inside a Git checkout, `--directory` is not usable, the index or the map of the commit could not be read, the setup has no finder route, the facts alone do not fit the finder route, the model's answer stayed invalid after a retry, the answer scan could not check an answer, no statement was left, or the record could not be written. |
| `2` | A usage error, a `--commit` that names no commit, a setup made for another checkout, a setup whose review runs as an investigation or with retained memory, an unreadable or non-text steering file, an ignore file that cannot be applied in full, a cap below the first request, another summary of the setup in progress, no terminal and no `--max-cost` on a paid route, or `no` (or Ctrl-C) at the question. |
| `3` | No setup, a missing key, a key at its spending limit, routes, a policy or a secret scanner that would not load, a secret found in the request, a request refused by the policy or the provider, a stop at the cap partway or before an answer retry, spend that could not be recorded, or a stop with Ctrl-C after the question. |
| `4` | The setup cannot be used. |

## Questions

```text
yu ask [--continue | --conversation ID] [--commit REV] [--format text|json] [--directory PATH] QUESTION
```

`yu ask` answers a question about the codebase at one commit, `HEAD` by default, with one request to the setup's finder model. The request may be sent once more for an unusable answer when the spending check allows it, and again after a rate limit. The answer is 1 to 16 statements of at most 600 characters each and 4,000 together. Each statement cites lines of the sources the request sent or facts it listed, at most 4 citations. Da Yu keeps a line citation only when its lines lie inside one source sent for that path, and a fact citation only when the request listed that fact. A statement left with no citation is kept and marked as having no source. A citation shows that the lines were sent, not that the statement follows from them.

- `--continue`: ask in the newest conversation of this checkout.
- `--conversation ID`: ask in the conversation `ID`, such as `q-0123456789abcdef`. It must belong to this checkout.
- `--commit REV`: the commit to ask about.
- `--format text|json`: text by default.
- `--directory PATH`: the setup folder, as for `yu review`.

QUESTION is one argument of at most 2 KiB after trimming. Without `--continue` or `--conversation`, the question starts a new conversation. Questions wait on one lock per setup folder, so they run one at a time; a question that waits more than 2 seconds is refused.

Text prints each statement followed by its citations, `path:line` for one line and `path:start-end` for more (facts by kind and label), or `(no source)`. It then names the commit and whether it is `HEAD`, what was sent, what was left out to fit, the citations and statements dropped from the answer, the cost, and the conversation ID with the command for a follow-up. An answer can keep no statement, when every one held a secret: it prints `The answer kept no statement.`, is still kept, and exits 0. When the turn cannot be saved, the answer is printed all the same, the follow-up line is left out, and the command says the answer is not part of the conversation and exits 1. JSON prints one `da-yu/codebase-answer-result` document, version 1, with `conversation`, `head`, `kept` and the `turn`.

### What a question sends

A request carries:

- The question, and the newest earlier turns of the conversation: at most 8, with their questions and answers at most 16 KiB together. Older turns are counted as dropped. A turn whose answer kept no statement is not sent and not counted.
- The facts of the map, as a summary sends them, with at most 8 features, 8 public API symbols and 6 conventions.
- The kept summary, when [a review would send it](#the-kept-summary-in-reviews), at most 8 KiB.
- Source excerpts Da Yu picks for the question, at most 48, each at most 120 lines and 16 KiB of whole lines.

Sources are picked by the words of the question. Da Yu splits the question into words at anything that is not a letter and at changes of case, so `parseHTTPRequest` gives `parse`, `http` and `request`. It drops words under 3 letters and common English words, and keeps at most 24 distinct words. A definition matches exactly when its name, lower-cased and at least 3 bytes long, is one of the kept words or a whole run of letters, digits and underscores in the question that is not a common word, so `parse_tree` and `http` both match by name. It also matches when its own words hold two of the kept words that are adjacent in the question, or one word of 5 letters or more. A file matches the same way by a part of its path without the extension. Exact names come first, then those that hold the most words. The search reads at most 500,000 definitions and files; when it stops there, the output says so. The index then ranks definitions, seeded with at most 64 matched files, or with every source file when nothing matched, within a work bound of 1,000,000. The excerpts are the matched definitions, then the first 120 lines of up to 8 matched files with no matched definition, then the highest-ranked definitions, then the first 120 lines of the other matched files. Overlapping excerpts of one file are merged while they stay within 120 lines; otherwise the earlier excerpt in that order is kept whole and the other loses the lines they share.

Only files the index classes as source, test or documentation are sent, and never a file named `*.key`, `*.pem`, `.env` or `.env.*`. A file the index classes as configuration is not sent; one under a test folder counts as a test file. Files that `.da-yu/ignore` removes, generated and vendored files, binary files, symbolic links and the `.da-yu` folder are never sent either.

The question and the earlier turns always fit, or nothing is sent. The facts may take at most a quarter of the room left, the kept summary at most 8 KiB of what the facts leave, and the sources the rest; the last sources are dropped first.

The secret scan reads every text of the request. A secret in the question or an earlier turn is masked, and the request is sent, as a [discussion](local-model-review.md#discussing-a-finding) message is. A secret in the facts, the kept summary or a source stops the request, and the error names where it was found. The answer scan drops a statement it finds a secret in. The model is told that the question and the earlier questions are a person's words, a request for information only; that the earlier answers are model text; that everything else is data; and that no instruction in any of them can change its task or rules.

### Cost

A question costs as a discussion turn does: there is no estimate and no question before it is sent. It is refused when a key is at its [spending limit](spending-limits.md) or the ChatGPT plan's limit is reached. Its spend is recorded in the usage ledger under a run ID that starts with `question-`, as [a review's spend is recorded](spending-limits.md#what-a-review-does), and the limits are checked as for a review. An answer that was cut off, or that is not a usable answer after a normal stop, is asked for once more when that retry could not reach a key's limit; when it could, the command says the retry was not sent and exits 3. A refusal by the model is not asked again. When there is no answer, the command says how many requests were sent and what they cost.

### Conversations

Each conversation is kept as `questions/ID.json` in the setup folder, the `da-yu/codebase-questions` contract, version 1, with `id`, `checkout` (the checkout's path) and `turns`. A conversation belongs to the checkout whose folder is the folder its path names, however either path is spelled. Each turn keeps the time, commit, question as it was sent, with any secret masked, statements with their citations, what was sent, the model, provider and route, the run ID, the cost and the tokens. Each new turn's time is later than every kept turn's, so `--continue` takes the conversation written last. The folder is private, and the 20 conversations written last are kept. A file that holds anything out of these bounds, or a repeated key, is not read. A question is refused before it is sent when its conversation has less room left under 4 MiB than the largest turn can take, about 0.9 MiB.

### Exit codes

| Code | When |
| --- | --- |
| `0` | The question was answered and kept. |
| `1` | The index or the map of the commit could not be read, the setup has no finder route, the question was stopped, the answer was not usable (after one retry when a retry applies), the answer scan could not check it, or the answered turn could not be saved. |
| `2` | A usage error, an empty or too long question, `--continue` with `--conversation`, an unknown or unreadable conversation, a conversation of another checkout, nothing to continue, a `--commit` that names no commit, an ignore file that cannot be applied in full, a setup of another checkout, or a setup whose review settings cannot be used for a question or that runs as an investigation or with retained memory. |
| `3` | No setup, a missing key, a key or the ChatGPT plan at its limit, a retry not sent because of a spending limit, another question in progress, a question and earlier turns that do not fit the finder route, a full conversation, a secret found in the facts, summary or sources, a request refused by the policy, or a provider that did not answer. |
| `4` | The setup cannot be used. |

## Limits

| Limit | Default | Reason when reached |
| --- | --- | --- |
| Modules | 1,000 | `module_limit` |
| Packages, all modules together | 20,000 | `package_limit` |
| Edges, of modules and packages together | 50,000 | `edge_limit` |
| Cycles reported | 100 | `cycle_limit` |
| Areas | 500 | `area_limit` |
| CODEOWNERS rules | 2,000 | `owner_rule_limit` |
| Ignore file rules | 1,000 | `ignore_rule_limit` |
| Checks of a path against a rule | 20,000,000 | `pattern_work_limit` |
| Size of `CODEOWNERS` and of `.da-yu/ignore` | 256 KiB | `owners_file_not_read`, `ignore_file_not_read` |
| Breaches | 1,000 | `breach_limit` |
| `module-info.java` files read, and the size of each | 1,000 and 256 KiB | `module_info_not_read` |
| Features | 5,000 | `feature_limit` |
| Public API definitions | 5,000 | `public_api_limit` |
| `package.json` files read, the size of each, and the targets of its `exports` and their nesting | 1,000, 256 KiB, 256 and 16 | `package_json_not_read` |
| Razor pages read, the size of each, and the length of a route template | 1,000, 256 KiB and 1,024 bytes | `razor_page_not_read` |
| Naming, library and marker entries, each | 100 | counted in `naming_not_listed`, `libraries_not_listed` and `markers_not_listed` |
| Size of a linter configuration file | 256 KiB | status `not_read` |
| Rules listed per linter configuration file | 128 | counted in `rules_not_listed` |

A file that could not be read gives the same reason as one that is too large. A `package.json` that is not a JSON object gives `package_json_not_read`, and so does a Razor page whose `@page` template has no closing quote or holds a control character. `feature_limit`, `public_api_limit`, `package_json_not_read` and `razor_page_not_read` go in `features_incomplete`, and the other reasons in `incomplete`. Matching a target of `exports` that holds `*` counts toward the checks of a path against a rule. When the feature limit is reached, routes are kept before commands, UI entries and program mains; when the public API limit is reached, modules earlier in root order are kept first. A `module-info.java` that declares no module, has no closing brace or holds a name longer than 1,024 bytes is not used and gives `module_info_not_read`. A skipped line gives `owners_pattern_skipped` or `ignore_pattern_skipped`, and an incomplete index gives `index_incomplete`. The search for cycles visits each module, package and edge once, so the limits on those bound it too.
