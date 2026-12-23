#!/usr/bin/env python3
"""Import Yunzhijia group messages into a WeKnora knowledge base."""
import argparse
from datetime import datetime
import getpass
import hashlib
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from zoneinfo import ZoneInfo

HERE = Path(__file__).resolve().parent
CLI = os.environ.get("WEKNORA_YZJ_CLI", str(HERE / "node_modules/.bin/yzj-cli"))
EXTENSIONS = {".pdf", ".docx", ".xlsx", ".pptx", ".md", ".txt", ".csv"}
MAX_BYTES = 32 * 1024 * 1024
SHANGHAI = ZoneInfo("Asia/Shanghai")
# Exclude historical bot commands from archived documents.
HISTORICAL_ARCHIVE_COMMAND = re.compile(r"归档\s*近\s*[0-9]{1,2}\s*天\s*消息")
ARCHIVE_BOT_NAME = "weknora测试机器人"
MAX_ARCHIVE_DAYS = 30


def cli(*args):
    result = subprocess.run([str(CLI), *args], capture_output=True, text=True, timeout=120)
    if result.returncode:
        try:
            reason = json.loads(result.stderr or result.stdout)["error"]["subtype"]
        except (ValueError, KeyError, TypeError):
            reason = f"exit {result.returncode}"
        raise RuntimeError(f"云之家 CLI 执行失败（{reason}）")
    return result.stdout


def message_rows(payload):
    while isinstance(payload, dict):
        if payload.get("success") is False:
            raise RuntimeError("云之家返回失败")
        payload = payload.get("list", payload.get("data"))
    if not isinstance(payload, list) or not all(isinstance(row, dict) and row.get("msgId") for row in payload):
        raise RuntimeError("云之家消息列表格式与预期不符")
    return payload


def classify(row, include_files):
    kind = row.get("msgType")
    content = str(row.get("content") or "").strip()
    param = row.get("param") or {}
    if isinstance(param, str):
        try:
            param = json.loads(param)
        except ValueError:
            param = {}
    if not isinstance(param, dict) or param.get("sysType") == "withdrawMsg":
        return None
    if kind == "file" and include_files:
        file_id = param.get("file_id")
        raw_name = param.get("name") or content.removeprefix("[文件]:").strip()
        name = re.split(r"[/\\]", raw_name)[-1]
        if file_id and Path(name).suffix.lower() in EXTENSIONS:
            return (name, str(file_id), None)
    if kind in {"text", "md", "richText"} and content.startswith("#归档"):
        content = content.removeprefix("#归档").strip()
        if content:
            return ("群消息.txt", None, content)
    return None


def archive_rows(group_id, since, until):
    cursor = None
    seen = {}
    while True:
        paging = ["--type", "newest"] if cursor is None else ["--type", "old", "--msg-id=" + cursor]
        for delay in (0, 2, 5, 12, 25):
            time.sleep(delay)
            try:
                rows = message_rows(json.loads(cli(
                    "im", "message", "list", "--group-id=" + group_id, "--limit", "20", *paging
                )))
                break
            except RuntimeError as error:
                if "（rate_limit）" not in str(error) or delay == 25:
                    raise
        if not rows:
            break
        dated = [
            (datetime.fromisoformat(row["sendTime"]).replace(tzinfo=SHANGHAI).timestamp(), row)
            for row in rows
        ]
        oldest, first = min(dated, key=lambda item: item[0])
        for timestamp, row in dated:
            if since <= timestamp < until:
                seen[str(row["msgId"])] = row
        if oldest < since or len(rows) < 20:
            break
        next_cursor = str(first["msgId"])
        if next_cursor == cursor:
            raise RuntimeError("云之家历史分页游标未前进")
        cursor = next_cursor
        time.sleep(2)
    return sorted(seen.values(), key=lambda row: row["sendTime"])


def classify_archive(row, bot_name):
    msg_id = str(row["msgId"])
    author = str(row.get("fromOpenId") or "")
    content = str(row.get("content") or "").strip()
    if (row.get("msgType") not in {"text", "md", "richText"} or
            msg_id.startswith("BOT-") or author.startswith("BOT-") or not content):
        return None
    param = row.get("param") or {}
    if isinstance(param, str):
        try:
            param = json.loads(param)
        except ValueError:
            param = {}
    if isinstance(param, dict) and param.get("sysType") == "withdrawMsg":
        return None
    command = content.removeprefix("@" + bot_name).lstrip(" ：:,，\t")
    if HISTORICAL_ARCHIVE_COMMAND.fullmatch(command):
        return None
    document = f"云之家群消息\n发送时间（北京时间）：{row['sendTime']}\n消息 ID：{msg_id}\n\n{content}\n"
    return ("云之家群消息.txt", None, document)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def upload(args, key, row, item):
    name, file_id, content = item
    source = {
        "source": "yunzhijia",
        "source_group_id": args.group_id,
        "source_message_id": str(row["msgId"]),
        "source_name": name,
    }
    if file_id:
        source["source_file_id"] = file_id
        with tempfile.TemporaryDirectory(prefix="yzj-sync-") as folder:
            target = Path(folder) / "attachment"
            cli("file", "download", "--id=" + file_id, "--output=" + str(target))
            if target.stat().st_size > MAX_BYTES:
                raise RuntimeError("附件超过试点脚本的 32 MiB 上限")
            contents = target.read_bytes()
    else:
        contents = content.encode("utf-8")
    if not contents:
        raise RuntimeError("文件内容为空")
    identifier = hashlib.sha256(f"{args.group_id}\0{row['msgId']}".encode()).hexdigest()[:16]
    # A stable filename lets the server recognize a retry after a lost response.
    safe_name = re.sub(r'[\x00-\x1f\x7f"<>:|?*]', "_", name)
    filename = f"{identifier}-{safe_name}"
    boundary = uuid.uuid4().hex
    def field(header, value):
        return f"--{boundary}\r\nContent-Disposition: form-data; {header}\r\n\r\n".encode() + value + b"\r\n"
    body = b"".join([
        field('name="metadata"', json.dumps(source, ensure_ascii=False).encode()),
        field(f'name="file"; filename="{filename}"', contents),
        f"--{boundary}--\r\n".encode(),
    ])
    kb_id = urllib.parse.quote(args.kb_id, safe="")
    url = f"{args.base_url}/api/v1/knowledge-bases/{kb_id}/knowledge/file"
    req = urllib.request.Request(url, data=body, headers={
        "Content-Type": f"multipart/form-data; boundary={boundary}", "X-API-Key": key
    })
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(req, timeout=90) as response:
            result = json.load(response)
        accepted = result.get("success") is True
    except urllib.error.HTTPError as error:
        if error.code != 409:
            raise RuntimeError(f"WeKnora 上传失败（HTTP {error.code}）") from None
        with error:
            result = json.load(error)
        accepted = result.get("code") == "duplicate_file"
    knowledge = result.get("data") or {}
    if not accepted or not knowledge.get("id"):
        raise RuntimeError("WeKnora 未确认文件已接收")
    return str(knowledge["id"])


def run_once(args, key, db):
    if args.archive_until is not None:
        since = args.archive_since
        if since is None:
            since = args.archive_until - args.archive_days * 86400
        rows = archive_rows(args.group_id, since, args.archive_until)
        selected = [(row, classify_archive(row, args.archive_bot_name)) for row in rows]
    else:
        rows = message_rows(json.loads(cli(
            "im", "message", "list", "--group-id=" + args.group_id, "--type", "newest", "--limit", str(args.limit)
        )))
        selected = [(row, classify(row, args.include_files)) for row in rows]
    candidates = sum(item is not None for _, item in selected)
    print(f"读到 {len(rows)} 条消息，匹配 {candidates} 条资料", flush=True)
    if not args.apply:
        return
    scope = json.dumps([args.base_url, args.kb_id, args.group_id])
    added = 0
    for row, item in selected:
        if item is None:
            continue
        msg_id = str(row["msgId"])
        with db:
            db.execute("BEGIN IMMEDIATE")
            if db.execute("SELECT 1 FROM imported WHERE scope=? AND message_id=?", (scope, msg_id)).fetchone():
                continue
            knowledge_id = upload(args, key, row, item)
            db.execute("INSERT INTO imported VALUES (?,?,?)", (scope, msg_id, knowledge_id))
            added += 1
            print(f"已接收 1 项，知识 ID {knowledge_id}。解析状态在 WeKnora 查看。", flush=True)
    if args.archive_until is not None:
        print(f"归档完成：提交 {added} 条，跳过已归档 {candidates - added} 条。", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--group-id", required=True, help="唯一允许读取的试点群 ID")
    parser.add_argument("--base-url", default="http://127.0.0.1:8080")
    parser.add_argument("--kb-id")
    parser.add_argument("--limit", type=int, choices=range(1, 21), default=20, metavar="1-20")
    parser.add_argument("--include-files", action="store_true", help="同时同步支持的普通文件")
    parser.add_argument("--apply", action="store_true", help="执行上传，默认只预览")
    parser.add_argument("--watch", type=int, metavar="秒", help="轮询最近消息，至少 10 秒")
    parser.add_argument("--archive-until", type=float, metavar="UNIX秒", help="群文本归档截止时间")
    parser.add_argument("--archive-since", type=float, metavar="UNIX秒", help="群文本归档开始时间")
    parser.add_argument("--archive-days", type=int, choices=range(1, MAX_ARCHIVE_DAYS + 1), default=7,
                        metavar=f"1-{MAX_ARCHIVE_DAYS}", help="归档最近几天的群文本，默认 7 天")
    parser.add_argument("--archive-bot-name", default=ARCHIVE_BOT_NAME, help="需要过滤归档命令的机器人名称")
    args = parser.parse_args()
    args.base_url = args.base_url.rstrip("/")
    url = urllib.parse.urlsplit(args.base_url)
    if args.apply and (not args.kb_id or url.scheme not in {"http", "https"} or
                       url.hostname not in {"127.0.0.1", "localhost", "::1"} or
                       url.username or url.password or url.path or url.query or url.fragment):
        parser.error("上传需要 --kb-id 和本机 WeKnora 地址")
    if args.watch is not None and args.watch < 10:
        parser.error("--watch 至少为 10 秒")
    if args.archive_until is not None and (args.watch is not None or args.include_files):
        parser.error("群文本归档与轮询、附件模式互斥")
    if args.archive_since is not None and (
        args.archive_until is None or not 0 <= args.archive_until - args.archive_since <= MAX_ARCHIVE_DAYS * 86400
    ):
        parser.error("归档起止时间需按顺序提供，范围最多 30 天")
    key = (os.environ.get("WEKNORA_API_KEY") or getpass.getpass("WeKnora API Key: ")) if args.apply else ""
    db = None
    if args.apply:
        state = os.environ.get("WEKNORA_YZJ_SYNC_STATE")
        if not state:
            data = HERE.parents[1] / "data/yunzhijia_archive"
            data.mkdir(mode=0o700, parents=True, exist_ok=True)
            state = data / "sync-state.sqlite3"
        db = sqlite3.connect(state, timeout=120)
        db.execute("CREATE TABLE IF NOT EXISTS imported (scope TEXT, message_id TEXT, knowledge_id TEXT, PRIMARY KEY(scope,message_id))")
    try:
        while True:
            try:
                run_once(args, key, db)
            except (RuntimeError, OSError, ValueError, subprocess.SubprocessError) as error:
                print(error, flush=True)
                if args.watch is None:
                    raise SystemExit(1) from None
            if args.watch is None:
                break
            time.sleep(args.watch)
    except KeyboardInterrupt:
        print("已停止轮询。")
    finally:
        if db is not None:
            db.close()


if __name__ == "__main__":
    main()
