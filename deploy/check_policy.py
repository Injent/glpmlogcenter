"""Fail closed until the repository owner configures the deployment boundary."""
import json
import os
import sys
from urllib.request import Request, urlopen


def validate(branch, environment, policies):
    if not branch.get("protected"):
        raise ValueError("Protect main: require a pull request, review, and successful verify checks")
    settings = environment.get("deployment_branch_policy") or {}
    if not settings.get("custom_branch_policies") or settings.get("protected_branches"):
        raise ValueError("production must allow selected branches/tags, with only the main branch selected")
    allowed = policies.get("branch_policies", [])
    if len(allowed) != 1 or allowed[0].get("name") != "main" or allowed[0].get("type") != "branch":
        raise ValueError("production must allow only branch main; no wildcard or tag rules")


def get(path):
    request = Request("https://api.github.com/repos/Injent/glpmlogcenter/" + path, headers={
        "Accept": "application/vnd.github+json", "User-Agent": "LogCenter-deploy-policy",
        "Authorization": "Bearer " + os.environ["GH_TOKEN"]})
    with urlopen(request, timeout=20) as response:
        return json.load(response)


if __name__ == "__main__":
    try:
        validate(get("branches/main"), get("environments/production"),
                 get("environments/production/deployment-branch-policies"))
    except Exception as error:
        print("Deployment blocked: " + str(error), file=sys.stderr)
        sys.exit(1)
