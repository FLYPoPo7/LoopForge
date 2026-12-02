#!/usr/bin/env python3
"""Rebuild an isolated real backend around an actual Docker LOOP checkout.

Requires a current Linux cmd/agentflow binary and an internal/engine test binary
(go test -c). No existing deployment configuration, database, or volume is used.
Only the resources created and labelled by this invocation are removed.
"""

import argparse
import hashlib
import json
import pathlib
import shutil
import subprocess
import time
import uuid


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", type=pathlib.Path, required=True)
    parser.add_argument("--fixture", type=pathlib.Path, required=True)
    parser.add_argument("--base-image", default="loopforge-platform:local")
    parser.add_argument("--mysql-image", default="mysql:8.4")
    parser.add_argument("--output", type=pathlib.Path, required=True)
    args = parser.parse_args()
    args.backend = args.backend.resolve(strict=True)
    args.fixture = args.fixture.resolve(strict=True)
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    context = output / "build-context"
    context.mkdir()
    tag = "lf-recovery-" + uuid.uuid4().hex[:12]
    label = "io.loopforge.recovery-test"
    image = "loopforge-workspace-rebuild-test:" + tag
    database, backend = tag + "-mysql", tag + "-backend"
    data, alternate, db_volume = tag + "-data", tag + "-alternate", tag + "-db"
    run_id = "run-" + tag
    report = {"testId": tag, "runId": run_id, "checks": [], "snapshots": {}, "instances": [],
              "backendSha256": hashlib.file_digest(args.backend.open("rb"), "sha256").hexdigest(),
              "fixtureSha256": hashlib.file_digest(args.fixture.open("rb"), "sha256").hexdigest()}
    containers, volumes, cached_images = [], [], set()
    mount = root = None

    def command(*argv, check=True, timeout=180):
        result = subprocess.run(argv, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        if check and result.returncode:
            raise RuntimeError(f"{argv[0]} {argv[1]} failed ({result.returncode}): {result.stdout}\n{result.stderr}")
        return result

    def docker(*argv, **kwargs):
        return command("docker", *argv, **kwargs)

    def inspect(kind, name):
        return json.loads(docker(kind, "inspect", name).stdout)[0]

    def check(name, condition):
        if not condition:
            raise AssertionError(name)
        report["checks"].append(name)
        print("PASS " + name, flush=True)

    def fixture(mode, volume=data, gate=""):
        result = docker("run", "--rm", "--label", f"{label}={tag}", "--network", tag,
                        "--mount", f"type=volume,source={volume},destination={mount}",
                        "-e", "AGENTFLOW_REBUILD_TEST=1", "-e", f"AGENTFLOW_REBUILD_TEST_DSN={dsn}",
                        "-e", f"AGENTFLOW_REBUILD_TEST_ROOT={root}", "-e", f"AGENTFLOW_REBUILD_TEST_RUN_ID={run_id}",
                        "-e", f"AGENTFLOW_REBUILD_TEST_IMAGE={image}", "-e", f"AGENTFLOW_REBUILD_TEST_MODE={mode}",
                        "-e", f"AGENTFLOW_REBUILD_TEST_GATE={gate}", "--entrypoint", "/test/engine.test", image,
                        "-test.run", "^TestWorkspaceContainerFixture$", "-test.v")
        lines = [line.split("=", 1)[1] for line in result.stdout.splitlines() if line.startswith("REBUILD_FIXTURE=")]
        if len(lines) != 1:
            raise RuntimeError("fixture did not return one evidence record: " + result.stdout)
        return json.loads(lines[0])

    def wait_state(name, predicate, volume=data, timeout=120):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            state = fixture("snapshot", volume)
            if predicate(state):
                report["snapshots"][name] = state
                print("OBSERVED " + name, flush=True)
                return state
            if state["status"] in ("failed", "cancelled", "succeeded"):
                raise AssertionError("unexpected terminal state: " + json.dumps(state))
            time.sleep(1)
        raise TimeoutError(name + ": " + json.dumps(state))

    def source_intact(name, state, original):
        check(name + ": unpublished commit object/HEAD", state.get("head") == original["head"] and state["head"] != state.get("originHead"))
        for key in ("commitSource", "indexSource", "source.txt", "extra.txt", "gitStatus"):
            check(name + ": " + key, state.get(key) == original[key])
        check(name + ": implementation not rerun", state["nodes"]["implement"]["attempt"] == 1)

    def start(hostname, volume=data):
        docker("run", "-d", "--name", backend, "--hostname", hostname, "--label", f"{label}={tag}",
               "--network", tag, "--mount", f"type=volume,source={volume},destination={mount}",
               "--mount", "type=bind,source=/var/run/docker.sock,destination=/var/run/docker.sock",
               "-e", f"AGENTFLOW_MYSQL_DSN={dsn}", "-e", "AGENTFLOW_SESSION_SECRET=isolated-rebuild-test-only",
               "-e", "AGENTFLOW_AUTH_REQUIRED=false", "-e", "AGENTFLOW_RUN_LEASE_TTL=3s",
               "-e", "AGENTFLOW_DRAIN_TIMEOUT=25s", "-e", "AGENTFLOW_BOT_WORKERS_ENABLED=false",
               "-e", f"AGENTFLOW_DOCKER_NETWORK={tag}", "-e", f"HOME={mount}/home", image,
               "-role", "worker", "-addr", ":8080", "-workspaces", root)
        if backend not in containers:
            containers.append(backend)
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            result = docker("exec", backend, "python3", "-c",
                            "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/api/health',timeout=2).read()", check=False)
            if result.returncode == 0:
                metadata = inspect("container", backend)
                assert metadata["Config"]["Hostname"] == hostname
                report["instances"].append({"id": metadata["Id"], "hostname": hostname, "volume": volume})
                return metadata["Id"]
            state = inspect("container", backend)["State"]
            if not state["Running"]:
                raise RuntimeError(docker("logs", backend).stdout + docker("logs", backend).stderr)
            time.sleep(1)
        raise TimeoutError("isolated backend health")

    def stop(phase):
        log = docker("logs", backend, check=False)
        (output / (phase + ".log")).write_text(log.stdout + log.stderr, encoding="utf-8")
        metadata = inspect("container", backend)
        assert metadata["Config"]["Labels"].get(label) == tag
        docker("stop", "--time", "35", backend, timeout=45)
        stopped = inspect("container", backend)
        check(phase + ": graceful backend stop", stopped["State"]["ExitCode"] == 0)
        docker("rm", backend)

    try:
        shutil.copyfile(args.backend, context / "agentflow")
        shutil.copyfile(args.fixture, context / "engine.test")
        (context / "Dockerfile").write_text(
            f"FROM {args.base_image}\nLABEL {label}=\"{tag}\"\n"
            "COPY --chmod=755 agentflow /app/bin/agentflow\nCOPY --chmod=755 engine.test /test/engine.test\n", encoding="utf-8")
        build = docker("build", "--pull=false", "-t", image, str(context), timeout=600)
        (output / "image-build.log").write_text(build.stdout + build.stderr, encoding="utf-8")
        print("BUILT isolated backend image", flush=True)
        docker("network", "create", "--label", f"{label}={tag}", tag)
        for volume in (data, alternate, db_volume):
            docker("volume", "create", "--label", f"{label}={tag}", volume)
            volumes.append(volume)
        mount = inspect("volume", data)["Mountpoint"]
        root = mount + "/workspaces"
        dsn = f"rebuild:rebuild-test-only@tcp({database}:3306)/workspace_rebuild_test?parseTime=true&loc=UTC"
        docker("run", "-d", "--name", database, "--label", f"{label}={tag}", "--network", tag,
               "--mount", f"type=volume,source={db_volume},destination=/var/lib/mysql",
               "-e", "MYSQL_DATABASE=workspace_rebuild_test", "-e", "MYSQL_USER=rebuild", "-e", "MYSQL_PASSWORD=rebuild-test-only",
               "-e", "MYSQL_ROOT_PASSWORD=rebuild-root-test-only", args.mysql_image,
               "--character-set-server=utf8mb4", "--collation-server=utf8mb4_unicode_ci")
        containers.append(database)
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            ready = docker("exec", "-e", "MYSQL_PWD=rebuild-test-only", database, "mysqladmin", "ping", "-h", "127.0.0.1", "-u", "rebuild", "--silent", check=False)
            if ready.returncode == 0:
                break
            time.sleep(1)
        else:
            raise TimeoutError("isolated MySQL readiness")
        fixture("seed")
        first_id = start("rebuild-before")
        original = wait_state("before-rebuild", lambda s: s["nodes"]["gate1"]["status"] == "waiting_approval")
        check("real implementation committed", original.get("commitSource") == "unpublished source")
        check("real staged and unstaged edits", original.get("indexSource") == "staged source" and original.get("source.txt") == "unstaged source\n")
        stop("before")
        second_id = start("rebuild-after")
        resumed = wait_state("after-rebuild", lambda s: s["nodes"]["gate1"]["status"] == "waiting_approval")
        check("new backend container", first_id != second_id)
        check("same storage identity", original["storageIdentity"] == resumed["storageIdentity"] == resumed["workspaceHost"])
        source_intact("first rebuild", resumed, original)
        fixture("approve", gate="gate1")
        wait_state("node-in-flight", lambda s: s["nodes"]["verify-running"]["status"] == "running" and s.get("scriptEntered"))
        stop("in-flight")
        third_id = start("rebuild-during-node")
        interrupted = wait_state("after-in-flight-rebuild", lambda s: s["nodes"]["gate2"]["status"] == "waiting_approval")
        check("in-flight node resumed successfully", interrupted["nodes"]["verify-running"]["status"] == "succeeded")
        check("another backend instance", third_id != second_id)
        source_intact("in-flight rebuild", interrupted, original)
        stop("repeat")
        start("rebuild-repeat")
        repeat = wait_state("after-repeated-rebuild", lambda s: s["nodes"]["gate2"]["status"] == "waiting_approval")
        source_intact("repeat rebuild", repeat, original)
        fixture("approve", gate="gate2")
        wait_state("after-normal-continuation", lambda s: s["nodes"]["gate3"]["status"] == "waiting_approval")
        stop("different-volume")
        fixture("forensic", alternate)
        start("rebuild-other-volume", alternate)
        fixture("approve", alternate, "gate3")
        foreign = wait_state("different-volume-blocked", lambda s: s["status"] == "failed", alternate)
        check("same path different volume rejected", foreign["storageIdentity"] != original["storageIdentity"])
        check("unknown binding retained", foreign["workspaceHost"] == original["workspaceHost"])
        check("forensic file retained", foreign.get("forensic") == "preserve alternate volume")
        check("no code execution on replacement volume", not foreign.get("invalidNodeWrote") and foreign["nodes"]["must-not-run"]["attempt"] == 0)
        preserved = fixture("snapshot")
        source_intact("original volume after rejection", preserved, original)
        report["passed"] = True
    except Exception as exc:
        report["passed"], report["error"] = False, str(exc)
        # A failed test may be blocked inside the backend. Capture Go stacks
        # from this labelled, disposable instance before collecting its logs.
        current = docker("container", "inspect", backend, check=False)
        if current.returncode == 0:
            metadata = json.loads(current.stdout)[0]
            if metadata["Config"]["Labels"].get(label) == tag and metadata["State"]["Running"]:
                docker("kill", "--signal=QUIT", backend, check=False)
        raise
    finally:
        # Discover only sandboxes mounted under this invocation's exact run
        # path. Never prune Docker globally or infer ownership from a name.
        if mount:
            ids = docker("ps", "-aq", check=False).stdout.split()
            for container_id in ids:
                meta_result = docker("container", "inspect", container_id, check=False)
                if meta_result.returncode:
                    continue
                metadata = json.loads(meta_result.stdout)[0]
                expected = root + "/" + run_id
                if any(m.get("Source", "") == expected for m in metadata.get("Mounts", [])):
                    cached_images.add(metadata["Config"]["Image"])
                    docker("rm", "-f", container_id, check=False)
        for name in reversed(containers):
            result = docker("container", "inspect", name, check=False)
            if result.returncode == 0 and json.loads(result.stdout)[0]["Config"]["Labels"].get(label) == tag:
                logs = docker("logs", name, check=False)
                (output / (name + ".log")).write_text(logs.stdout + logs.stderr, encoding="utf-8")
                docker("rm", "-f", name, check=False)
        for volume in volumes:
            metadata = inspect("volume", volume)
            assert metadata.get("Labels", {}).get(label) == tag
            docker("volume", "rm", volume, check=False)
        network = docker("network", "inspect", tag, check=False)
        if network.returncode == 0 and json.loads(network.stdout)[0].get("Labels", {}).get(label) == tag:
            docker("network", "rm", tag, check=False)
        for cached in cached_images:
            metadata = docker("image", "inspect", cached, check=False)
            if metadata.returncode == 0 and json.loads(metadata.stdout)[0]["Config"].get("Labels", {}).get(label) == tag:
                docker("image", "rm", cached, check=False)
        built = docker("image", "inspect", image, check=False)
        if built.returncode == 0 and json.loads(built.stdout)[0]["Config"].get("Labels", {}).get(label) == tag:
            docker("image", "rm", image, check=False)
        assert context.resolve().parent == output and context.name == "build-context"
        shutil.rmtree(context)
        (output / "report.json").write_text(json.dumps(report, indent=2, ensure_ascii=False), encoding="utf-8")
        print("REPORT " + str(output / "report.json"), flush=True)


if __name__ == "__main__":
    main()
