"""Checks the memory budget in actual Go compilation and analysis actions."""

_GoActions = provider(fields = ["actions"])

def _collect_go_actions(target, _ctx):
    return [_GoActions(actions = target.actions)]

_go_actions = aspect(implementation = _collect_go_actions)

def _go_action_memory_test_impl(ctx):
    expected = ["GoCompilePkg", "RunNogo"]
    seen = {}
    failures = []
    for action in ctx.attr.target_under_test[_GoActions].actions:
        if action.mnemonic in expected:
            seen[action.mnemonic] = True
            actual = action.env.get("GOMEMLIMIT", "<absent>")
            if actual != "4GiB":
                failures.append("%s GOMEMLIMIT=%s, want 4GiB" % (action.mnemonic, actual))
    for mnemonic in expected:
        if mnemonic not in seen:
            failures.append("No %s action was inspected" % mnemonic)
    return [AnalysisTestResultInfo(
        success = not failures,
        message = "\n".join(failures) if failures else "Go compiler and nogo memory budgets are pinned",
    )]

go_action_memory_test = rule(
    implementation = _go_action_memory_test_impl,
    analysis_test = True,
    test = True,
    attrs = {"target_under_test": attr.label(mandatory = True, aspects = [_go_actions])},
)
