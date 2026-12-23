"""Durable local worker for the WeKnora Yunzhijia archive tool."""
import argparse
from contextlib import closing
import getpass
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import threading
from urllib.parse import urlsplit


ROOT = Path(__file__).resolve().parent


def open_queue(path):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT, 0o600)
    os.close(fd)
    return sqlite3.connect(path, timeout=5)


def prepare_queue(db):
    db.execute("""CREATE TABLE IF NOT EXISTS requests (
        message_id TEXT PRIMARY KEY, until_time REAL NOT NULL,
        status TEXT NOT NULL DEFAULT 'pending', days INTEGER NOT NULL DEFAULT 7,
        since_time REAL, group_id TEXT, kb_id TEXT, bot_name TEXT
    )""")
    columns = {row[1] for row in db.execute("PRAGMA table_info(requests)")}
    for column in ("group_id", "kb_id", "bot_name"):
        if column not in columns:
            db.execute(f"ALTER TABLE requests ADD COLUMN {column} TEXT")


def enqueue(binding, message_id, since, until, group_id, kb_id, bot_name, *, shared_channel=None):
    if not message_id or len(message_id) > 128 or not 0 < until - since <= 30 * 86400:
        raise ValueError("归档时间范围无效")
    queue_key = f"{shared_channel}:{message_id}" if shared_channel else message_id
    with closing(open_queue(binding["queue_path"])) as db, db:
        db.execute("BEGIN IMMEDIATE")
        prepare_queue(db)
        if db.execute("SELECT 1 FROM requests WHERE message_id IN (?,?)", (queue_key, message_id)).fetchone():
            return "duplicate"
        if db.execute("SELECT 1 FROM requests WHERE status='pending'").fetchone():
            return "busy"
        db.execute(
            """INSERT INTO requests (message_id, since_time, until_time, group_id, kb_id, bot_name)
               VALUES (?,?,?,?,?,?)""", (queue_key, since, until, group_id, kb_id, bot_name)
        )
    return "queued"


def upload(config, binding, since, until, group_id, kb_id, bot_name):
    if not group_id or not kb_id:
        raise RuntimeError("归档任务缺少来源群或知识库")
    key = subprocess.run(
        ["/usr/bin/security", "find-generic-password", "-a", getpass.getuser(),
         "-s", binding["keychain_service"], "-w"],
        capture_output=True, text=True, timeout=8, check=True,
    ).stdout.strip()
    if not key:
        raise RuntimeError("归档密钥不可用")
    return subprocess.run(
        [sys.executable, "-B", str(ROOT / "sync.py"), "--apply",
         "--group-id=" + group_id, "--kb-id=" + kb_id,
         "--base-url", config["base_url"], "--archive-bot-name=" + bot_name,
         "--archive-since", str(since), "--archive-until", str(until)],
        env={**os.environ, "PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
             "WEKNORA_API_KEY": key, "WEKNORA_YZJ_CLI": config["cli"],
             "WEKNORA_YZJ_SYNC_STATE": config["state"]},
        timeout=45 * 60,
    ).returncode


def work(config, binding):
    wait = threading.Event()
    schema_ready = False
    while True:
        try:
            if not Path(binding["queue_path"]).exists():
                wait.wait(2)
                continue
            with closing(open_queue(binding["queue_path"])) as db:
                if not schema_ready:
                    with db:
                        db.execute("BEGIN IMMEDIATE")
                        prepare_queue(db)
                    schema_ready = True
                row = db.execute("""SELECT message_id, until_time,
                    COALESCE(since_time, until_time - days * 86400), group_id, kb_id, bot_name
                    FROM requests WHERE status='pending' ORDER BY rowid LIMIT 1""").fetchone()
            if row:
                message_id, until, since, group_id, kb_id, bot_name = row
                try:
                    done = upload(
                        config, binding, since, until,
                        group_id or binding.get("group_id"),
                        kb_id or binding.get("kb_id"),
                        bot_name if bot_name is not None else binding.get("bot_name", ""),
                    ) == 0
                except (OSError, RuntimeError, subprocess.SubprocessError):
                    done = False
                status = "done" if done else "failed"
                with closing(open_queue(binding["queue_path"])) as db, db:
                    db.execute("UPDATE requests SET status=? WHERE message_id=?", (status, message_id))
                print(f"群消息归档任务结束，状态 {status}。", flush=True)
        except sqlite3.Error as error:
            schema_ready = False
            print(f"归档队列暂不可用（{type(error).__name__}）。", flush=True)
        wait.wait(2)


def load_config(path):
    with open(path, encoding="utf-8") as file:
        config = json.load(file)
    if urlsplit(config["base_url"]).hostname not in ("127.0.0.1", "localhost", "::1"):
        raise ValueError("归档只允许写入本机 WeKnora")
    return config


def start_workers(path):
    config = load_config(path)
    queues = {}
    for bindings in (config.get("channels", {}), config.get("knowledge_bases", {})):
        for binding in bindings.values():
            if not binding.get("queue_path") or not binding.get("keychain_service"):
                continue
            queue_path = Path(binding["queue_path"]).resolve()
            if queue_path in queues:
                raise ValueError("归档队列路径重复")
            queues[queue_path] = binding
    for binding in queues.values():
        threading.Thread(target=work, args=(config, binding), daemon=True).start()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True)
    parser.add_argument("--channel", required=True)
    parser.add_argument("--group-id", required=True)
    parser.add_argument("--kb-id", required=True)
    parser.add_argument("--bot-name", default="")
    parser.add_argument("--message-id", required=True)
    parser.add_argument("--since", type=float, required=True)
    parser.add_argument("--until", type=float, required=True)
    args = parser.parse_args()
    config = load_config(args.config)
    binding = config["knowledge_bases"][args.kb_id]
    print(enqueue(binding, args.message_id, args.since, args.until, args.group_id, args.kb_id,
                  args.bot_name, shared_channel=args.channel), flush=True)


if __name__ == "__main__":
    main()
