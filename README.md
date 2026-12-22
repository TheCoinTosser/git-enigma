# Git Enigma

![Git Enigma — Plaintext locally. Encrypted upstream.](docs/enigma.svg)

**Use ordinary Git locally and store encrypted history on a Git server.** Git Enigma encrypts each file’s contents and full path, along with commit messages, author information and annotated tag data. Your working tree, index and local history stay readable, so `git diff`, `git blame`, merges and rebases work as usual.

[Quick start](#quick-start) · [Existing repository](#existing-repository) · [IDE setup](#ides-and-gui-clients) · [How it works](#how-it-works) · [Security](#security-and-limits) · [Troubleshooting](#troubleshooting) · [Build](#build-and-test)

> [!WARNING]
> **Experimental software.** Git Enigma has not had an independent security audit. Start with a disposable project and an empty upstream. Keep a separate backup of your repository and your key. Losing the only key makes the encrypted history unrecoverable.

## What the host sees

Suppose you change the login screen and commit it as `Fix sign-in error`. Open the same revision in your editor and on the host, and you’ll see two different trees.

```text
Your checkout                         Encrypted upstream
─────────────────────────────         ─────────────────────────────
Fix sign-in error                     enigma-v2

├── .gitignore                        ├── 31bc90d1…
├── README.md                         ├── 58ac42f3…
├── src/                              ├── b4fe611c…
│   └── auth/                         └── meta
│       └── login.go
└── git-remote-key.txt  (ignored)
```

In this example the revision introduces three chunks. Each opaque name is the Git object ID of one encrypted chunk, abbreviated here. The encrypted `meta` manifest records how to rebuild the revision from its parents. The host sees branch names, tag names, history shape and how much new data each revision introduces.

## Quick start

Install Git with its standard shell. Put **both** `git-enigma` and `git-remote-enigma` from the same build on your `PATH`. Windows uses the `.exe` versions. On Linux and macOS, run `chmod +x git-enigma git-remote-enigma` in the extracted directory. You can also [build from source](#build-and-test).

Run `git enigma` to confirm Git can find the tool. Choose a mode for this checkout.

| | Proxy · default | Helper |
|---|---|---|
| Best fit | IDEs and GUIs with built-in Git engines | Terminal and clients that invoke native Git |
| Local connection | Authenticated HTTP on `127.0.0.1` | Git launches `git-remote-enigma` |
| What stays running | `git enigma serve` | No background process |
| Setup | `git enigma init` | `git enigma init --mode helper` |

Both modes use the same encrypted format. Teammates can choose independently.

**Already have commits?** Follow [Existing repository](#existing-repository) to keep your history and test an encrypted copy alongside your current checkout. If your upstream already uses Git Enigma, skip to [Clone on another computer](#4-clone-on-another-computer).

### 1. Start a new repository

Create an **empty** repository on your Git host. Skip the host’s README, license and initial commit. The server must support atomic pushes. For a new local project, run the following commands.

```sh
git init -b main my-project
cd my-project
git enigma init
```

For helper mode, replace the last command with `git enigma init --mode helper`.

Initialization generates a random 32-byte key or reuses a valid one at the repository root. It writes the Base64 key to `git-remote-key.txt` and adds `/git-remote-key.txt` to `.gitignore`. **Back up the key outside the checkout now.** Commands that remove ignored files, including `git clean -fdx`, can delete it.

### 2. Connect the encrypted upstream

Replace the example URL with your own HTTPS or SSH address. Use the **Enigma** command so Git’s `origin` points to the local integration.

```sh
git enigma remote add origin git@example.org:team/vault.git
git add .gitignore
git commit -m "Ignore the local encryption key"
git remote -v
```

Expect a loopback URL in proxy mode or an `enigma://` URL in helper mode. Git Enigma stores the actual upstream address in the Git common directory under `enigma/config.json`. Use a credential manager or SSH agent for the host. Keep credentials out of the URL.

### 3. Push and verify

**Proxy only** — start the server in the checkout and leave this terminal open. Stop it with Ctrl+C when idle.

```sh
git enigma serve
```

In another terminal in the same checkout, or directly in helper mode, run the following commands.

```sh
git enigma doctor
git push -u origin HEAD
git rev-parse HEAD
```

Open the host’s file browser. You should see opaque names and `meta`. Record the local commit ID from the last command so you can compare it with a fresh clone.

From here, use ordinary `git add`, `git commit`, `git push`, `git fetch` and `git pull`. Publish other local branches with `git push origin --all` and tags with `git push origin --tags`.

### 4. Clone on another computer

Install both executables and transfer the key through a separate secure channel. Choose a destination directory that does not exist.

```sh
git enigma clone git@example.org:team/vault.git my-copy --key /secure/path/key.txt
cd my-copy
git rev-parse HEAD
```

For the same branch and revision, the commit ID should match the original checkout. Clone bootstraps through the helper, then configures the selected mode. Start `git enigma serve` for the default proxy, or append `--mode helper` to the clone command to stay in helper mode.

If the host has no default branch, specify `--branch main`. For Git repositories using SHA-256 object IDs, specify `--format sha256` and use the same format on both ends. The default Git object format is SHA-1. File encryption uses AES-256-GCM in either case.

## Existing repository

You can keep your existing commits, branches and tags. Git Enigma requires a checkout with **no configured remotes** and a **new, empty upstream** that supports atomic pushes. The steps below create a separate working copy so you can verify the result while keeping the original checkout and its remote intact.

> [!IMPORTANT]
> Anything already published in plaintext remains on the old host. During the transition, pushes from your original checkout still go to the old remote.

### Inspect the original checkout

Start in the root of your existing repository. These examples use `my-project` for its directory name, `main` for its primary branch and `origin` for its current remote. Substitute your own names.

```sh
git status --short --branch
git remote -v
git rev-parse --is-shallow-repository
git rev-parse --show-object-format
```

Use a full checkout. Commit any changes you want to transfer and keep a separate backup. The copy includes committed history only. Stashes, untracked files, local settings and hooks stay in the original checkout. For a large project, allow space for the second checkout and temporary repositories during the first push and verification.

If you have remotes, refresh your view of their branches and tags. Review any branches that are behind or have diverged before choosing which tips to publish.

```sh
git fetch --all --tags
git branch -avv
git tag --list
```

**Already have a local-only repository?** If `git remote -v` printed nothing, you can skip the copy and go straight to [Connect the new host](#connect-the-new-host) in your existing checkout.

### Copy branches and tags

Choose an unused sibling directory and a temporary branch name absent from your source. If the source uses SHA-256, add `--object-format=sha256` to `git init`.

```sh
git init -b enigma-import ../my-project-encrypted
cd ../my-project-encrypted
git fetch --no-tags ../my-project 'refs/heads/*:refs/heads/*' 'refs/tags/*:refs/tags/*'
git switch main
```

Fetching by path copies all **local** branches and tags, including unpushed commits, without configuring a remote. The temporary branch disappears when you switch to `main` because it has no commits.

If a branch exists only as `origin/release` in the original checkout, import it explicitly. Repeat for each remote-only branch you want. Choose a different destination name if a local branch already uses that name.

```sh
git fetch --no-tags ../my-project refs/remotes/origin/release:refs/heads/release
```

Check `git branch -v` and `git tag --list` against the original. Confirm `git remote -v` prints nothing.

### Connect the new host

Create an empty upstream without an initial commit, README or license. Replace the example URL below with its address. For helper mode use `git enigma init --mode helper` in place of the first command.

```sh
git enigma init
git enigma remote add origin git@example.org:team/vault.git
git check-ignore -v git-remote-key.txt
git remote -v
```

**Back up `git-remote-key.txt` outside the checkout.** Confirm the key is ignored and both origin URLs point to loopback or `enigma://`. If setup changed `.gitignore`, commit that change. This adds one commit on the current branch and preserves all earlier commit IDs.

```sh
git add .gitignore
git commit -m "Ignore the local encryption key" -- .gitignore
```

Other branches may predate this ignore rule. Before switching branches, also add `/git-remote-key.txt` on its own line in `.git/info/exclude` in each checkout. This local rule keeps the key ignored even when a branch has no `.gitignore`.

For proxy mode, run `git enigma serve` and leave it running. In another terminal in the same checkout, or directly in helper mode, publish the branches and tags you reviewed. To publish only the main branch, run `git push -u origin main` and skip the tag push.

```sh
git enigma doctor
git push -u origin --all
git push origin --tags
```

### Verify before switching

Compare the local branch and tag IDs with the IDs returned through Git Enigma. Then restore a fresh checkout in an unused directory, using the same new upstream URL. The verification clone uses helper mode so it needs no second proxy.

```sh
git show-ref --heads --tags
git ls-remote --refs origin
git enigma clone git@example.org:team/vault.git ../my-project-check --key git-remote-key.txt --branch main --mode helper
git rev-parse main
git -C ../my-project-check rev-parse HEAD
git -C ../my-project-check fsck --full
```

For SHA-256 repositories append `--format sha256` to the clone command. The two `rev-parse` results should match, and the host’s web interface should show encrypted objects. Once verified, open `my-project-encrypted` in your IDE for daily work. If verification fails, keep using the original checkout while you investigate.

## IDEs and GUI clients

Restart the application after changing `PATH`, open the initialized checkout and use its normal fetch, pull and push controls. Keep the local `origin` URL intact.

| Credential | Where it belongs |
|---|---|
| **Repository key** | Only in the root key file and secure backups. Never enter it in a login prompt. |
| **Local proxy token** | If a GUI prompts for the loopback URL, use username `enigma` and the output of `git enigma token` as the password. Treat this token as a secret. |
| **Git host login** | Configure HTTPS credentials or SSH access for the account running Git Enigma. |

Native Git gets the proxy token through a scoped credential helper. Clients that manage credentials independently may prompt for it. Make sure any system HTTP proxy bypasses `127.0.0.1`.

<details>
<summary><strong>Switch modes or serve several projects</strong></summary>

Stop the current proxy before switching. Run `git enigma mode helper` to use the native helper, or `git enigma mode proxy` followed by `git enigma serve` to use HTTP. Switching modes leaves upstream history intact.

Each checkout has its own loopback port. Choose a fixed port at setup with `git enigma init --port 4765`. One process can serve multiple proxy checkouts.

```sh
git enigma serve /path/to/project-a /path/to/project-b
```

</details>

## How it works

### Two routes through one engine

```mermaid
flowchart LR
    subgraph local["Your computer"]
        direction TB
        cli["Native Git"] --> helper["Remote helper"]
        gui["IDE or Git GUI"] --> proxy["Loopback HTTP proxy"]
        helper --> engine["Git Enigma"]
        proxy --> engine
        key["Local AES key"] -.-> engine
    end
    engine <-->|"Encrypted Git objects"| host[("Git host")]
    classDef mint fill:#113b3c,stroke:#55d9bf,color:#edfffc
    classDef violet fill:#322855,stroke:#b59bff,color:#f5efff
    class helper,proxy,engine mint
    class host violet
```

Both routes create two temporary bare repositories. One holds the encrypted objects fetched from the host. The other holds verified plaintext objects for Git’s normal upload and receive processes. Neither route replaces your checkout’s index or rewrites your local history.

### A push and a fetch

```mermaid
sequenceDiagram
    participant A as Your Git client
    participant E as Git Enigma
    participant H as Git host
    A->>E: Push local commits
    E->>H: Negotiate missing objects using cached tips
    H-->>E: Encrypted history
    E->>E: Verify history and check expected branch tips
    E->>E: Compress and encrypt new chunks and metadata
    E->>H: Atomic push with explicit leases
    alt Host accepts
        H-->>E: Updated references
        E-->>A: Push succeeded
    else Host rejects or a branch moved
        E-->>A: Push failed
    end
    A->>E: Fetch
    E->>H: Request missing encrypted objects
    H-->>E: Encrypted objects
    E->>E: Authenticate, decrypt and verify object IDs
    E-->>A: Original Git objects and references
```

A temporary pre-receive hook checks the branch tips before sending updates. Each lease asks the host to accept a change only if the corresponding remote reference still has its expected value. An atomic push applies all requested updates together. After a fetch, `git pull` lets local Git perform the merge or rebase using your usual settings.

### One merge, three views

![Commit graph showing different upstream IDs and identical original and restored IDs across a merge](docs/history.svg)

The example uses abbreviated, illustrative IDs. The encrypted commit has a different tree, author and message, so it gets a different ID. Its authenticated manifest preserves the original object bytes and parent relationships. During restoration, Git Enigma checks the reconstructed IDs, including those of merge commits and annotated tags.

### How a one-byte edit is stored

Version 2 uses FastCDC to split a file at boundaries determined by its contents. The target size is 16 KiB, with a 4 KiB minimum and 64 KiB maximum. The final chunk can be shorter. After an insertion, boundaries can line up again further down the file.

```text
First revision      [ A ][ B ][ C ][ D ][ E ][ F ]
                       │    │         │    │    │
After an edit       [ A ][ B ][ X ][ D ][ E ][ F ]
                                 │
New remote data                  X   +   encrypted meta
```

1. Git Enigma compares directory trees against the first parent and skips unchanged subtrees.
2. For each changed file it matches chunk fingerprints against the previous version, other chunks in the same commit and indexed chunks from reachable ancestors. A match can become a copy instruction that names a verified Git blob and byte range. Adjacent ranges can share one instruction.
3. New chunks are compressed with Zstandard when that saves space. Each new chunk is encrypted independently using AES-256-GCM. Each encryption uses a fresh random 12-byte nonce and a 16-byte authentication tag.
4. The encrypted `meta` manifest holds the file recipes, changed tree records including names and modes, original commit or tag bytes, and parent links. On fetch, Git Enigma reconstructs the files and verifies their Git IDs.

**Measured example** · In a Windows integration test with a local bare remote, a one-byte edit to a seeded 10 MiB binary added about 26 KiB of Git objects. An incremental fetch received two blobs, the changed chunk and the manifest. Renaming the file added only a manifest. These measurements exclude network protocol overhead. Rewriting an already compressed archive can still change most chunks.

### Metadata cache

The default cache lives in `.git/enigma/metadata.v2` for a standard checkout. It contains encrypted commit mappings, remote tips, chunk fingerprints and source locations, plus a Git pack of remote commits and trees. File contents and encrypted manifest blobs are excluded. The cache grows with history and chunk count. It can be substantial for repositories with many small files.

```sh
git enigma status                 # Show cache size
git enigma config cache off       # Remove the cache and disable it
git enigma config cache metadata  # Rebuild on the next sync
```

Stop any running proxy before changing the setting and restart it afterward. Set `ENIGMA_TRACE=1` to log cache activity. Set `ENIGMA_NO_CACHE=1` for a cold check in the process running the helper or server.

A warm checkout uses its existing plaintext Git objects and advertises known encrypted commits to the host. A cold clone, missing local tips, an unreadable cache or disabled caching can require a full download. HTTP discovery and transfer are separate requests. Changed history still triggers Git integrity checks and a metadata rebuild. Files are processed in memory, and temporary repositories need free disk space. Test with a copy of your project before migrating a large history.

## Security and limits

| Protected from the host | Still visible to the host |
|---|---|
| File contents, paths and directory names | Encrypted sizes, new chunk counts and reuse patterns |
| Commit messages, author details and original timestamps | Push activity, access identity and commit graph |
| Original annotated tag data | Branch names, tag names and reference changes |

- **Guard the key.** Git Enigma checks the index and rejects the reserved root key path in outgoing history, even after deletion. A copy under another name can still be committed. Everyone with the key can decrypt and create authenticated data.
- **Protect local storage.** The checkout, index, history and temporary plaintext repository contain readable data. Normal cleanup removes temporary repositories. A crash may leave files in the system temporary directory. Protect the configuration file and proxy token too.
- **Trust the workstation.** The proxy carries plaintext over authenticated loopback HTTP. Anyone with the token can read and push through the running proxy. Helper mode avoids opening a listening port.
- **Keep independent backups.** A host can delete or roll back references to older valid commits. Authentication detects altered ciphertext but cannot prove that a valid snapshot is the newest one. Force pushes and deletions retain their usual consequences.
- **Stay within the key’s usage limit.** Go’s [random-nonce GCM guidance](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce) limits a key to 2³² encryptions. Count new chunks, manifests, encrypted cache writes and retries across every collaborator. Git Enigma has no automatic usage counter or key rotation.

> [!IMPORTANT]
> Only the configured remote goes through Git Enigma. **Pushing directly to a hosting URL can publish plaintext.** Each checkout supports one configured upstream. The host’s code browser, diffs, pull requests and ordinary CI checkouts see encrypted data.

Git LFS transfers, submodule repositories, notes, custom refs, shallow or partial history and tags targeting blobs or trees are outside the supported workflow. Gitlinks are preserved. Use portable filenames. The tool rejects unsafe path components, backslashes and colons.

## Troubleshooting

Start with `git enigma status` for local checks. With a configured remote, `git enigma doctor` also contacts the upstream and checks the advertised history using available metadata.

| Symptom | Next step |
|---|---|
| Git cannot find Enigma | Check both executable names and the client’s `PATH`. Restart the IDE. |
| Connection refused on `127.0.0.1` | Run `git enigma serve` in the correct checkout and check the printed port. |
| GUI keeps asking for credentials | Verify the prompt is for the loopback endpoint, then use the [proxy credentials](#ides-and-gui-clients). |
| Wrong key or corrupted encrypted data | Stop pushing. Check the upstream and compare the key with a trusted backup. Generating another key cannot restore the existing history. |
| Key file found in history | Inspect `git log --all -- git-remote-key.txt`. Removing the latest copy leaves earlier commits intact. Treat a previously published key as exposed. |
| Push rejected or confirmation lost | Fetch and inspect the remote tip before retrying. The server may already have accepted the update. |
| Atomic push unsupported | Use an upstream that supports atomic pushes. Git Enigma requires that capability. |

## Build and test

Use Go 1.25 or newer and Git. The same program selects its role from the executable name. On Windows, append `.exe` to both output names.

```sh
go build -o bin/git-enigma .
go build -o bin/git-remote-enigma .
go test -count=1 ./...
go vet ./...
```

Tests create disposable Git repositories and a loopback listener. Run them on a filesystem where Git hooks can execute. Set `ENIGMA_TEST_BINARY` to test a prebuilt executable.

| Environment | Verification |
|---|---|
| Windows x64 and Ubuntu x64 under WSL | Native Git integration suite passed |
| Ubuntu with libgit2 1.7.2 | Authenticated HTTP clone and branch push passed |
| macOS and ARM64 targets | Cross-compiled only |

The builds are unsigned. Individual IDEs, GUI credential managers and hosted Git services can behave differently. Test a round trip with your own client and host before moving a project.
