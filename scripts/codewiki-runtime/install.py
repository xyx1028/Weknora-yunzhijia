"""Install the reviewed streaming/batching patch into the pinned CodeWiki v2.

Run with the Python interpreter from the CodeWiki virtual environment. Changes
are version/anchor checked and originals are backed up beside the target files.
"""

import importlib.util
import shutil
from pathlib import Path

ROOT = Path(importlib.util.find_spec("codewiki").origin).parent / "src" / "be"
MARKER = "# WeKnora streaming and bounded clustering v1"


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise RuntimeError(f"CodeWiki version mismatch: expected one anchor {old[:100]!r}")
    return text.replace(old, new, 1)


def patch_llm(text):
    text = replace_once(text, "import inspect\n", "import inspect\n" + MARKER + "\nfrom .weknora_streaming import complete_stream, model_request_stream\n")
    needle = "    def _validate_completion(self, response: chat.ChatCompletion) -> chat.ChatCompletion:"
    text = replace_once(text, needle, "    async def request(self, messages, model_settings, model_request_parameters):\n        return await model_request_stream(self, messages, model_settings, model_request_parameters)\n\n" + needle)
    # Only the OpenAI-compatible call_llm branch is changed. Other providers
    # retain their own protocol clients and existing behavior.
    start = text.index("def call_llm(")
    end = text.index("\ndef _is_unsupported_token_param_error", start)
    body = text[start:end]
    if body.count("client.chat.completions.create(") != 2:
        raise RuntimeError("CodeWiki call_llm implementation changed")
    body = body.replace("client.chat.completions.create(", "complete_stream(client,")
    return text[:start] + body + text[end:]


def patch_clusters(text):
    text = replace_once(text, "import ast\n", "import ast\n" + MARKER + "\n")
    start = text.index("def _cluster_batch_fits(")
    end = text.index("\ndef partition_leaf_nodes_by_structure", start)
    text = text[:start] + '''def _cluster_batch_fits(node_ids: list[str], config: Config, prompt: str = "") -> bool:
    """Bound node count, repeated-ID output size, and the complete input prompt."""
    max_nodes = min(64, getattr(config, "max_leaf_nodes_per_cluster", DEFAULT_MAX_LEAF_NODES_PER_CLUSTER))
    id_budget = min(1200, max(1, config.max_tokens // 4))
    return (len(node_ids) <= max_nodes
            and count_tokens("\\n".join(node_ids)) <= id_budget
            and (not prompt or count_tokens(prompt) <= 6000))

''' + text[end:]
    start = text.index("    def chunk(nodes:")
    end = text.index("    def split(nodes:", start)
    text = text[:start] + '''    def chunk(nodes: list[str]) -> list[list[str]]:
        # Check every slice: IDs can vary greatly even inside the same file.
        groups: list[list[str]] = []
        current: list[str] = []
        for node in nodes:
            if not fits([node]):
                raise ValueError("A clustering entry cannot fit the bounded prompt budget")
            if current and not fits(current + [node]):
                groups.append(current)
                current = []
            current.append(node)
        if current:
            groups.append(current)
        return groups

''' + text[end:]
    text = replace_once(text,
        "candidates, components, lambda ids: _cluster_batch_fits(ids, config)",
        "candidates, components, lambda ids: _cluster_batch_fits(\n            ids, config, format_cluster_prompt(\n                format_potential_core_components(ids, components)[0],\n                current_module_tree, current_module_name,\n            )\n        )")
    text = replace_once(text,
        "    if len(batches) == 1:\n",
        "    print(f\"[CodeWiki cluster] batch=0 total={len(batches)} state=planned\", flush=True)\n\n    if len(batches) == 1:\n")
    text = replace_once(text,
        "        for i, batch in enumerate(batches, 1):\n",
        "        for i, batch in enumerate(batches, 1):\n            print(f\"[CodeWiki cluster] batch={i} total={len(batches)} state=starting nodes={len(batch)}\", flush=True)\n")
    text = replace_once(text,
        "                    cache_hits += 1\n",
        "                    cache_hits += 1\n                    print(f\"[CodeWiki cluster] batch={i} total={len(batches)} state=cached\", flush=True)\n")
    text = replace_once(text,
        "            _merge_module_trees(module_tree, partial)\n",
        "            _merge_module_trees(module_tree, partial)\n            print(f\"[CodeWiki cluster] batch={i} total={len(batches)} state=complete\", flush=True)\n")
    return text


def main():
    prepared = {}
    for name, patch in (("llm_services.py", patch_llm), ("cluster_modules.py", patch_clusters)):
        path = ROOT / name
        text = path.read_text()
        if MARKER in text:
            print(f"Already patched: {name}")
            continue
        updated = patch(text)
        compile(updated, str(path), "exec")
        prepared[path] = updated
    helper = Path(__file__).with_name("weknora_streaming.py")
    compile(helper.read_text(), str(helper), "exec")
    shutil.copy2(helper, ROOT / helper.name)
    for path, text in prepared.items():
        backup = path.with_suffix(".py.weknora-original")
        if not backup.exists():
            shutil.copy2(path, backup)
        path.write_text(text)
        print(f"Patched: {path.name}")


if __name__ == "__main__":
    main()
