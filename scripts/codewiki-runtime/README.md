# CodeWiki streaming and bounded clustering

This integration targets CodeWiki 2.0.0 at commit
`bfa95b6b201a12164e8713d4a802639a1c9a6dbe`, installed in the local CodeWiki venv.
It keeps the selected model and existing Wiki instructions.

Apply and verify with the CodeWiki interpreter:

```sh
/Users/kingdee/.local/share/codewiki/bin/python3.12 scripts/codewiki-runtime/install.py
/Users/kingdee/.local/share/codewiki/bin/python3.12 -m unittest discover -s scripts/codewiki-runtime -v
```

The installer checks source anchors before modifying either module, is
idempotent, and saves `*.py.weknora-original` backups beside the modified files.
Reapply after reinstalling CodeWiki. A different upstream implementation must
be reviewed if anchor checks fail.

- Text completions use OpenAI SDK streaming and assemble the response before
  parsing. Agent calls use Pydantic AI's native streaming assembler; tool
  arguments are complete before the agent runs a tool.
- A response has a 120-second idle/read timeout, a 10-second connection timeout,
  and WeKnora's existing outer task deadline. Regularly arriving chunks can
  continue past 10 minutes. No total-runtime timeout is disabled in WeKnora.
- Missing finish reasons, output limits and transport errors discard partial
  responses. They cannot be published as successful model output.
- Clustering preserves directory ordering and every input entry, with at most
  64 entry points, 1200 identifier tokens and 6000 complete prompt tokens per
  batch. An indivisible oversized entry raises an error.
- Successful batches use CodeWiki's existing validation/cache mechanism.
  WeKnora may still clear staging when it restarts a full sync.
- Diagnostic lines contain request IDs, numeric counters and statuses only.
  They never contain source text, generated prose, reasoning or credentials.

Rollback: stop the current sync first, restore the two backed-up Python modules,
and restart generation. Existing Python processes retain already imported code.
