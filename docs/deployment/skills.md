# Serving skills to MCP clients

The gateway can serve [Agent Skills](https://agentskills.io/specification) from a
directory you own, through the MCP
[Skills extension](https://modelcontextprotocol.io/seps/2640-skills-extension).
A client that supports the extension lists the skills its key may use and loads
one on demand. The feature is off by default and needs no database migration.

The files stay plain Markdown in your own repository. They remain usable without
the gateway and without any particular AI provider.

## Directory

One folder per skill, with `SKILL.md` and optional supporting files:

```text
skills/
  release-notes/
    SKILL.md
    templates/entry.md
```

- The folder name is the skill name: 1-64 lowercase letters, digits and single
  inner hyphens. It must equal `name` in the header. `anthropic-skills` is reserved.
- The header needs `name` and `description` (at most 1024 characters).
- Quote header values that YAML versions read differently, such as `"yes"`,
  `"0755"`, `"12:30"` or `"2026-01-02"`. Anchors, aliases, tags, merge keys,
  duplicate keys and Windows line endings are refused. Clients compare the header
  field by field, so an ambiguous one would fail there.
- Close quotes and `[ ]` or `{ }` lists on the line where they open. For long text
  use `>-` with an indented block. Indent with spaces. Put a space after `&` unless
  it is inside a word such as `R&D`. The last field must not be a `|` or `>` block;
  use `|-` or `>-` there.
- Every file in the folder is published. A hidden file, a symlink, a special file
  or a name outside `A-Z a-z 0-9 . - _` rejects the whole skill.
- Files and dot-folders next to the skill folders, such as `README.md` and
  `.git`, are ignored.

| Limit | Value |
| --- | --- |
| Skills | 100, and 512 KiB for the whole list |
| Files in a skill | 64 |
| Size of a file | 128 KiB |
| Size of a skill | 2 MiB |
| All skills together | 32 MiB |
| Address of a file | 256 bytes, 10 path segments |

A skill that breaks a rule is not published. The others keep working. The reason
appears in the gateway log and on the client permissions page.

## Setup

```text
GATEWAY_SKILLS_ENABLED=true
GATEWAY_SKILLS_DIR=/skills
```

`GATEWAY_SKILLS_DIR` must be an absolute path to an existing directory, not a
symlink. Otherwise the gateway does not start. In a container, mount it read-only:

```yaml
volumes:
  - ./skills:/skills:ro
```

Then open **Connection**, choose a client, select skills under **Skills** and
save. Every key starts with no skills, including keys with shared access.

If several gateways share one registry, upgrade all of them before you grant the
first skill. An older one refuses the whole registry and stops serving tools.

## Clients without the Skills extension

```text
GATEWAY_SKILLS_TOOLS_ENABLED=true
```

This optional flag, off by default, adds two read-only tools for clients that only
support MCP tools:

- `list_skills` returns the name and description of each skill the key may use.
- `read_skill` takes a `name` and returns `SKILL.md` as plain text, followed by the
  paths of the skill's other text files. Pass one of them as `path` to read it.
  Files that are not text are available only through the extension.

Rights are the same as for the extension: the client permissions page controls
both. A forbidden skill, an unknown skill and an unknown file all get
`skill unavailable`. Arguments that do not match the tool's schema, such as a name
with capital letters, get `invalid gateway arguments`.

Every client sees both tools, including clients that support the extension and
clients with no skills. The server instructions tell the model to use them only if
the client does not already list the gateway's skills. They also say that text from
`read_skill` may be followed as the owner's instructions, but never overrides the
user, safety rules, confirmations or permissions. This is guidance to the model,
not enforcement.

Reconnect a client after changing the flag so that it reloads tools and
instructions. A client with its own list of allowed tools needs both names added.
Without `GATEWAY_SKILLS_ENABLED=true` the flag has no effect.

## Releasing a change

The directory is read again at most once every 60 seconds, when a client asks.
Size, digest and content of each file come from the same read. Clients verify
them, so a client holding an older entry refuses the new file until it refreshes
the skill.

Replace a skill folder in one step where you can: prepare the new version next to
the live directory and rename it into place. Do not replace the mounted directory
itself, because a container keeps the old mount.

If the directory cannot be read, the gateway serves no skills until it can.

## Access

- A skill right is separate from tool rights. It opens no tools, and a skill
  whose tools are not allowed still loads, but its calls are refused.
- Rights are checked on every list, get, file read and skill tool call, on both `/mcp` and
  `/mcp/oauth`. A forbidden skill and an unknown one get the same answer.
- Revoking a right stops new requests. Text already loaded into a chat stays there.
- Every client allowed to use a skill can read all of its files. Never put
  passwords, tokens or keys in a skill.
- A skill is an instruction to an agent. Whoever can change the directory can
  steer every agent that uses it, so review changes as code and keep the
  gateway's copy read-only. The gateway never runs files from a skill.

With [auditing](agent-acl.md) enabled, each get, file read and `read_skill` call is
recorded as a `skill` event with the address and outcome, never the content. Listing
and calls refused for invalid arguments are not recorded.

## Checking with Claude Code

Run `/mcp`, select the server and look for **Protocol** `2026-07-28` and
**View skills**. Then run `/<server>:<skill>`. Use an interactive session: Claude
Code does not request skills in `claude -p`, GitHub Actions or the Agent SDK.
Clients that do not support the extension keep seeing the same tools as before,
unless you enable the skill tools.

## Rollback

1. Set `GATEWAY_SKILLS_ENABLED=false` and restart. The methods and the two skill
   tools disappear; other tools are not affected. `GATEWAY_SKILLS_DIR` and
   `GATEWAY_SKILLS_TOOLS_ENABLED` are ignored. To remove only the tools, set
   `GATEWAY_SKILLS_TOOLS_ENABLED=false`.
2. Before starting an older binary, clear the skills of every client on the
   **Connection** page. The block stays visible while a client has skills, even
   with the feature off. Older binaries refuse a registry that contains the
   `skill_allowlist` field.
