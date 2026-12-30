import base64
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import project


class ProjectTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root=Path(self.tmp.name)
        self.cp=b"original synthetic checkpoint"
        self.obj={"version":1,"commit":"a"*40,"tree":"b"*40,
                  "checkpoint_sha256":project.digest(self.cp),"dependency_sha256":"c"*64,
                  "toolchain":"go version go1.27.5 linux/arm64"}
        (self.root/"checkpoint.gz").write_bytes(self.cp)
        raw=json.dumps(self.obj).encode()
        (self.root/"project.json").write_bytes(raw)
        self.mark=project.digest(raw)
        self.a=SimpleNamespace(client="/trusted/holodeck",address="localhost:9443",server_name="",
                               ca="ca",cert="cert",key="key",session="fixed",suite="go")

    def test_manifest_verification(self):
        with patch("project.verified_dependencies",return_value=self.obj["dependency_sha256"]):
            self.assertEqual(project.load_project(self.root,self.mark,"deps"),(self.obj,self.cp))
            with self.assertRaises(ValueError):
                project.load_project(self.root,"0"*64,"deps")
            (self.root/"checkpoint.gz").write_bytes(b"tampered")
            with self.assertRaises(ValueError):
                project.load_project(self.root,self.mark,"deps")

    def test_fixed_profile_policy(self):
        a=SimpleNamespace(workspace_image="sha256:"+"1"*64,validator_image="sha256:"+"2"*64,
                          client_fingerprint="a"*64,output=self.root/"policy.json")
        project.policy(a)
        cfg=json.loads(a.output.read_text())
        self.assertEqual(cfg["capacity"]["max_active"],1)
        self.assertEqual(a.output.stat().st_mode & 0o777,0o600)
        self.assertEqual(cfg["profiles"][1]["fixed_command"],"/holodeck-go-validate")
        with self.assertRaises(FileExistsError):
            project.policy(a)

    def test_opt_in_postgres_policy_requires_distinct_image(self):
        a=SimpleNamespace(workspace_image="sha256:"+"1"*64,validator_image="sha256:"+"2"*64,
                          postgres_validator_image="sha256:"+"3"*64,
                          client_fingerprint="a"*64,output=self.root/"pg-policy.json")
        project.policy(a)
        cfg=json.loads(a.output.read_text())
        self.assertEqual(len(cfg["profiles"]),3)
        self.assertEqual(cfg["profiles"][2]["fixed_command"],"/holodeck-go-postgres-validate")
        self.assertEqual(cfg["profiles"][2]["image_digest"],a.postgres_validator_image)
        self.assertEqual(cfg["capabilities"][2]["name"],project.POSTGRES_VALIDATOR)
        self.assertEqual(cfg["principals"][0]["grants"][2]["capability"],project.POSTGRES_VALIDATOR)
        a.postgres_validator_image=a.workspace_image
        with self.assertRaises(ValueError):
            project.policy(a)

    def test_open_preserves_stable_ids_and_checks_restore(self):
        report=self.root/"report"
        report.mkdir()
        w=project.Workflow(self.a,report)
        sid="a"*32
        ticket={"id":"b"*32,"sandbox_id":sid,"generation":"1","state":"OPERATION_STATE_ACCEPTED"}
        identity={"commit":self.obj["commit"],"tree":self.obj["tree"],"bundle_sha256":self.obj["checkpoint_sha256"],"repository":"project"}
        done={**ticket,"state":"OPERATION_STATE_SUCCEEDED","exit_code":0,
              "stdout":base64.b64encode(json.dumps(identity).encode()).decode()}

        jj_ticket={**ticket,"id":"c"*32}
        jj_done={**jj_ticket,"state":"OPERATION_STATE_SUCCEEDED",
                 "exit_code":0}
        vals=[{"id":sid,"generation":"1","workspace":True,"capability":project.WORKSPACE,
               "state":"SANDBOX_STATE_READY"},
              {"size":len(self.cp),"sha256":project.digest(self.cp),"executable":False},
              ticket,done,jj_ticket,jj_done]
        with patch.object(w,"call",side_effect=[json.dumps(v).encode() for v in vals]) as call:
            w.open(self.obj,self.cp)
            self.assertEqual(w.sid,sid)
            self.assertEqual(call.call_args_list[0].args,("open-workspace","fixed",project.WORKSPACE))
            self.assertEqual(call.call_args_list[1].args,("upload",sid,"1","fixed-source","initial.gz"))
            self.assertEqual(call.call_args_list[2].args[:6],("run-workspace",sid,"1","fixed-restore","/holodeck-workspace","restore"))
            self.assertEqual(call.call_args_list[3].args,("wait",ticket["id"]))
            self.assertTrue((report/"restore-terminal.json").exists())
            self.assertEqual(call.call_args_list[4].args[:6],
                             ("run-workspace",sid,"1","fixed-jj-init",
                              "/bin/sh","-ec"))
            self.assertIn("jj metaedit --update-author",
                          call.call_args_list[4].args[6])
            self.assertIn("jj git init --colocate",
                          call.call_args_list[4].args[6])
            self.assertEqual(call.call_args_list[4].args[-2:],
                             (self.obj["commit"],self.obj["tree"]))
            self.assertEqual(call.call_args_list[5].args,
                             ("wait",jj_ticket["id"]))
            self.assertTrue((report/"jj-init-terminal.json").exists())


    def test_missing_jujutsu_blocks_onboarding(self):
        report = self.root / "missing-jj"
        report.mkdir()
        w = project.Workflow(self.a, report)
        sid = "a" * 32
        ticket = {"id": "b" * 32, "sandbox_id": sid,
                  "generation": "1"}
        identity = {
            "commit": self.obj["commit"],
            "tree": self.obj["tree"],
            "bundle_sha256": self.obj["checkpoint_sha256"],
            "repository": "project",
        }
        restored = {
            **ticket, "state": "OPERATION_STATE_SUCCEEDED",
            "exit_code": 0,
            "stdout": base64.b64encode(
                json.dumps(identity).encode()
            ).decode(),
        }
        jj_ticket = {**ticket, "id": "c" * 32}
        failed = {
            **jj_ticket, "state": "OPERATION_STATE_FAILED",
            "exit_code": 127,
        }
        responses = [
            {"id": sid, "generation": "1", "workspace": True,
             "capability": project.WORKSPACE,
             "state": "SANDBOX_STATE_READY"},
            {"size": len(self.cp),
             "sha256": project.digest(self.cp),
             "executable": False},
            ticket, restored, jj_ticket, failed,
        ]

        with patch.object(
            w, "call",
            side_effect=[json.dumps(v).encode() for v in responses],
        ) as call:
            with self.assertRaises(RuntimeError):
                w.open(self.obj, self.cp)

            self.assertEqual(call.call_count, 6)
            self.assertTrue(
                (report / "jj-init-terminal.json").exists()
            )

    def test_accept_retires_warm_workspace_before_validating(self):
        report=self.root/"acceptance"
        report.mkdir()
        self.a.project=self.root
        self.a.verifier="/trusted/holodeck-checkpoint"
        self.a.suite="smiddy-postgres"
        w=project.Workflow(self.a,report)
        w.sid="a"*32
        validator="b"*32
        retired={"id":w.sid,"generation":"1","state":"SANDBOX_STATE_RETIRED"}
        validated={"sandbox_id":validator}
        finished={"id":validator,"generation":"1","state":"SANDBOX_STATE_RETIRED"}
        responses=[self.cp,json.dumps(retired).encode(),b"accepted",json.dumps(finished).encode()]
        with patch.object(w,"step") as step, patch.object(w,"call",side_effect=responses) as call, \
             patch.object(w,"done",return_value=validated), \
             patch("project.subprocess.run",return_value=SimpleNamespace(returncode=0,stdout=b"verified")) as verify:
            w.accept(self.obj,self.cp)
            self.assertEqual([c.args[0] for c in step.call_args_list],["warm-test","postgres-start","postgres-status","database-test"])
            self.assertIn("SMIDDY_TEST_DATABASE_URL",step.call_args_list[-1].args[-1])
            self.assertEqual([c.args[0] for c in call.call_args_list],["export-checkpoint","retire","submit","inspect"])
            self.assertEqual(call.call_args_list[2].args,("submit","fixed-validate",project.POSTGRES_VALIDATOR,"/holodeck-go-postgres-validate"))
            self.assertEqual(verify.call_args.args[0][1:3],["-profile",project.POSTGRES_PROFILE])
            self.assertEqual(call.call_args_list[2].kwargs,{"data":self.cp,"stdin":True})
            self.assertEqual((report/"validation-evidence.json").read_bytes(),b"verified")

    def test_uncertain_ticket_does_not_report_success(self):
        report=self.root/"report"
        report.mkdir()
        w=project.Workflow(self.a,report)
        ticket={"id":"b"*32,"sandbox_id":"a"*32,"generation":"1"}
        bad={**ticket,"state":"OPERATION_STATE_UNCERTAIN"}
        with patch.object(w,"call",return_value=json.dumps(bad).encode()):
            with self.assertRaises(RuntimeError):
                w.done(json.dumps(ticket).encode(),"test","a"*32)
        self.assertTrue((report/"test-terminal.json").exists())


if __name__=="__main__":
    unittest.main()
