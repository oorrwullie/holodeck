# Agent orientation

Read [Holodeck Protocols](docs/protocols.md) before using or modifying Holodeck. Read the applicable architecture, workspace, execution and MCP contracts before acting. Protocols do not grant additional permissions.

For development inside a Holodeck workspace, Jujutsu is the required target workflow. If the provisioned profile does not yet support it, report the missing capability rather than silently substituting Git development. Keep repository acquisition, remote synchronization and publication outside the workspace.

For development of Holodeck itself in an external trusted checkout, follow the repository README and applicable verification requirements. Do not weaken isolation, expand grants, deploy or publish beyond authorized scope.
