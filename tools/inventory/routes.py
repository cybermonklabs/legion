def route(graph, public):
    chain = [public]
    while (kind := graph.rules[chain[-1]].kind) in (
        "timed_service_test",
        "service_test",
        "service_test_binary",
    ):
        links = graph.values(
            chain[-1], "service" if kind == "timed_service_test" else "test"
        )
        if len(links) != 1 or links[0] not in graph.rules or links[0] in chain:
            raise ValueError(f"{chain[-1]}: no unique execution rule")
        chain.append(links[0])
    return chain


def env_of(graph, label):
    return {entry["key"]: entry["value"]
            for entry in graph.rules[label].attrs.get("env", {}).get("stringDictValue", ())}
