# Git Enigma

![Git Enigma — Plaintext locally. Encrypted upstream.](docs/enigma.svg)

**Use ordinary Git locally and store encrypted history on a Git server.** Git Enigma encrypts each file’s contents and full path, along with commit messages, author information and annotated tag data. Your working tree, index and local history stay readable, so `git diff`, `git blame`, merges and rebases work as usual.

[Quick start](#quick-start) · [IDE setup](#ides-and-gui-clients) · [How it works](#how-it-works) · [Security](#security-and-limits) · [Troubleshooting](#troubleshooting) · [Build](#build-and-test)

> [!WARNING]
> **Experimental software.** Git Enigma has not had an independent security audit. Start with a disposable project and an empty upstream. Keep a separate backup of your repository and your key. Losing the only key makes the encrypted history unrecoverable.

## What the host sees

Suppose you change the login screen and commit it as `Fix sign-in error`. Open the same revision in your editor and on the host, and you’ll see two different trees.

```text
Your checkout                         Encrypted upstream
─────────────────────────────         ─────────────────────────────
Fix sign-in error                     enigma-v1

├── .gitignore                        ├── 31bc90d1…
├── README.md                         ├── 58ac42f3…
├── src/                              ├── b4fe611c…
│   └── auth/                         └── meta
│       └── login.go
└── git-remote-key.txt  (ignored)
```

Each opaque name is the Git object ID of an encrypted file, abbreviated here. The encrypted `meta` file records how to rebuild the original tree and commit. The host can still see branch and tag names, the shape of the history and which encrypted files changed.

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

### 1. Prepare a repository

Create an **empty** repository on your Git host. Skip the host’s README, license and initial commit. The server must support atomic pushes. For a new local project, run the following commands.

```sh
git init -b main my-project
cd my-project
git enigma init
```

For helper mode, replace the last command with `git enigma init --mode helper`.

<details>
<summary><strong>Already have a local repository?</strong></summary>

Back it up and inspect `git remote -v` and `git branch -a`. Preserve remote-only branches before disconnecting old remotes. Setup requires a checkout with no configured remotes and refuses to replace one automatically. Run only the initialization command in the existing repository, then connect a new empty upstream.

A previous host retains any plaintext you already published. Connecting a new encrypted upstream cannot retract those copies.

</details>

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
    E->>H: Fetch encrypted branches and tags
    H-->>E: Encrypted history
    E->>E: Verify history and check expected branch tips
    E->>E: Encrypt new files and commit metadata
    E->>H: Atomic push with explicit leases
    alt Host accepts
        H-->>E: Updated references
        E-->>A: Push succeeded
    else Host rejects or a branch moved
        E-->>A: Push failed
    end
    A->>E: Fetch
    E->>H: Request encrypted history
    H-->>E: Encrypted objects
    E->>E: Authenticate, decrypt and verify object IDs
    E-->>A: Original Git objects and references
```

A temporary pre-receive hook checks the branch tips before sending updates. Each lease asks the host to accept a change only if the corresponding remote reference still has its expected value. An atomic push applies all requested updates together. After a fetch, `git pull` lets local Git perform the merge or rebase using your usual settings.

### One merge, three views

![Commit graph showing different upstream IDs and identical original and restored IDs across a merge](docs/history.svg)

The example uses abbreviated, illustrative IDs. The encrypted commit has a different tree, author and message, so it gets a different ID. Its authenticated manifest preserves the original object bytes and parent relationships. During restoration, Git Enigma checks the reconstructed IDs, including those of merge commits and annotated tags.

### Inside an encrypted file

```text
                       One Git blob
┌───────────┬─────────────────────────┬──────────────────────────┐
│ GE1 + NUL │ Encrypted relative path │ Encrypted file contents  │
│  4 bytes  │ nonce · ciphertext · tag│ nonce · ciphertext · tag │
└───────────┴─────────────────────────┴──────────────────────────┘
```

The full path, such as `src/auth/login.go`, and the contents each use a fresh 12-byte nonce and a 16-byte authentication tag. The content authentication also binds the bytes to their path. The encrypted `meta` manifest links those blobs to the original tree, commit or tag and its parents.

| Change to a file | What the next encrypted snapshot uses |
|---|---|
| Same path and contents | The existing encrypted blob, when available in the loaded history |
| Edited contents | A new encrypted blob |
| Renamed file | A new encrypted blob because the path changed |
| Deleted file | No entry in the new snapshot. Earlier commits still contain it. |

**Performance matters for large histories.** Reusing a blob saves encryption work. Each request still downloads and validates the full reachable history because there is no persistent cache. A single HTTP operation can involve multiple requests. Files are processed in memory. This version is best suited to small repositories.

## Security and limits

| Protected from the host | Still visible to the host |
|---|---|
| File contents, paths and directory names | Encrypted sizes, file counts and blob reuse |
| Commit messages, author details and original timestamps | Push activity, access identity and commit graph |
| Original annotated tag data | Branch names, tag names and reference changes |

- **Guard the key.** Git Enigma checks the index and rejects the reserved root key path in outgoing history, even after deletion. A copy under another name can still be committed. Everyone with the key can decrypt and create authenticated data.
- **Protect local storage.** The checkout, index, history and temporary plaintext repository contain readable data. Normal cleanup removes temporary repositories. A crash may leave files in the system temporary directory. Protect the configuration file and proxy token too.
- **Trust the workstation.** The proxy carries plaintext over authenticated loopback HTTP. Anyone with the token can read and push through the running proxy. Helper mode avoids opening a listening port.
- **Keep independent backups.** A host can delete or roll back references to older valid commits. Authentication detects altered ciphertext but cannot prove that a valid snapshot is the newest one. Force pushes and deletions retain their usual consequences.
- **Stay within the key’s usage limit.** Go’s [random-nonce GCM guidance](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce) limits a key to 2³² encryptions. Count paths, contents, manifests and retries across every collaborator. Git Enigma has no automatic usage counter or key rotation.

> [!IMPORTANT]
> Only the configured remote goes through Git Enigma. **Pushing directly to a hosting URL can publish plaintext.** Each checkout supports one configured upstream. The host’s code browser, diffs, pull requests and ordinary CI checkouts see encrypted data.

Git LFS transfers, submodule repositories, notes, custom refs, shallow or partial history and tags targeting blobs or trees are outside the supported workflow. Gitlinks are preserved. Use portable filenames. The tool rejects unsafe path components, backslashes and colons.

## Troubleshooting

Start with `git enigma status` for local checks. With a configured remote, `git enigma doctor` also contacts the upstream and verifies the reachable history.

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

Use Go 1.24 or newer and Git. The same program selects its role from the executable name. On Windows, append `.exe` to both output names.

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
