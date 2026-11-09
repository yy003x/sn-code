import argparse
import json
import os
from pathlib import Path
import subprocess


def main():
    parser = argparse.ArgumentParser(description="Explicit live-provider acceptance in an isolated directory")
    parser.add_argument("--binary", default="build/hycode")
    parser.add_argument("--config-dir", default=str(Path.home() / ".hycode/agent"))
    parser.add_argument("--model", action="append", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    os.umask(0o077)
    binary = str(Path(args.binary).resolve())
    output = Path(args.output).resolve()
    output.mkdir(parents=True, exist_ok=False)
    config_dir = output / "agent"
    config_dir.mkdir()
    models = (Path(args.config_dir) / "models.json").read_bytes()
    (config_dir / "models.json").write_bytes(models)
    env = dict(os.environ, HYCODE_CODING_AGENT_DIR=str(config_dir), HOME=str(output), PATH="/usr/bin:/bin")
    receipts = []
    for index, model in enumerate(args.model):
        cwd = output / f"task-{index}"
        cwd.mkdir()
        marker = f"hycode-go-live-{index}-中文"
        prompt = f"Use the write tool to create marker.txt with exactly this text (no newline): {marker}. Then use the read tool to verify it. Only operate in the current directory. Finally reply HYCODE_LIVE_OK."
        command = [binary, "--mode", "json", "--no-mcp", "--no-skills", "--no-extensions", "--tools", "write,read", "--max-turns", "8", "--model", model, prompt]
        result = subprocess.run(command, cwd=cwd, env=env, capture_output=True, text=True, timeout=180)
        (cwd / "events.jsonl").write_text(result.stdout)
        (cwd / "stderr.txt").write_text(result.stderr)
        if result.returncode:
            raise SystemExit(f"{model}: exit {result.returncode}\n{result.stderr[-3000:]}")
        events = [json.loads(line) for line in result.stdout.splitlines()]
        tools = [e.get("toolName") for e in events if e["type"] == "tool_execution_end"]
        assert "write" in tools and "read" in tools, tools
        assert (cwd / "marker.txt").read_text() == marker
        assert all(not e.get("message", {}).get("isError") for e in events if e["type"] == "tool_execution_end")
        receipts.append({"model": model, "tools": tools, "file_verified": True})
        print(f"{model}: real write/read and persisted session passed", flush=True)
        if index == 0:
            resume = subprocess.run([binary, "--continue", "--mode", "json", "--no-mcp", "--no-skills", "--no-extensions", "--tools", "read", "--max-turns", "4", "Read the file created in the previous conversation and verify the exact marker from that conversation. Finally reply HYCODE_RESUME_OK."], cwd=cwd, env=env, capture_output=True, text=True, timeout=180)
            (cwd / "resume-events.jsonl").write_text(resume.stdout)
            (cwd / "resume-stderr.txt").write_text(resume.stderr)
            assert resume.returncode == 0, resume.stderr[-3000:]
            resumed = [json.loads(line) for line in resume.stdout.splitlines()]
            assert any(e["type"] == "tool_execution_end" and e.get("toolName") == "read" and marker in "".join(b.get("text", "") for b in e.get("message", {}).get("content", [])) for e in resumed)
            receipts[-1]["resume_verified"] = True
            print("Persisted session: real model resume and previous tool context passed", flush=True)
    (output / "receipt.json").write_text(json.dumps(receipts, ensure_ascii=False, indent=2) + "\n")
    print(f"Evidence: {output}")


if __name__ == "__main__":
    main()
