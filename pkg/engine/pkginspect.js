// Describes the exports of a package as JSON. ct runs it in the VM right after
// the package, so getters, exceptions and endless loops meet the usual limits.
(() => {
  // How deep objects inside objects are searched for functions.
  const maxDepth = 5;

  const typeOf = (def) => {
    if (def.preserveUnknown) return "any";
    if (def.enum) return def.enum.map((v) => JSON.stringify(v)).join(" | ");
    if (def.intOrString) return "integer | string";
    if (def.type === "array") return def.items ? arrayOf(grouped(def.items)) : "any[]";
    if (def.type === "object" && !def.properties && def.additionalProperties)
      return "map[string]" + grouped(def.additionalProperties);
    return typeof def.type === "string" ? def.type : "any";
  };
  const grouped = (def) => {
    const type = typeOf(def);
    return type.includes(" | ") ? "(" + type + ")" : type;
  };

  // (map[string]any)[] is a list of maps, map[string]any[] a map of lists.
  const arrayOf = (type) => (type.startsWith("map[") ? "(" + type + ")" : type) + "[]";

  // A list or a map without a description of its own shows the one of its values.
  const descriptionOf = (def) => {
    const inner = def.items || def.additionalProperties;
    return def.description || (inner ? descriptionOf(inner) : "");
  };

  const childPath = (path, key) => {
    if (!/^[A-Za-z_$][\w$]*$/.test(key)) return path + "[" + JSON.stringify(key) + "]";
    return path === "" ? key : path + "." + key;
  };

  // The options of a schema in the order it declares them, each followed by
  // the fields inside it. A list, because Go maps lose the order.
  const flatten = (def, path, out) => {
    if (def.preserveUnknown) return out;
    if (def.items) return flatten(def.items, path + "[]", out);
    if (!def.properties)
      return def.additionalProperties
        ? flatten(def.additionalProperties, path === "" ? "<key>" : path + ".<key>", out)
        : out;
    for (const key of Object.keys(def.properties)) {
      const field = def.properties[key];
      const name = childPath(path, key);
      const option = {
        name,
        type: typeOf(field),
        required: !field.optional,
        description: descriptionOf(field),
      };
      // undefined and functions have no JSON form: no default to show.
      const value = JSON.stringify(field.default);
      if (value !== undefined) option.default = JSON.parse(value);
      out.push(option);
      flatten(field, name, out);
    }
    return out;
  };

  const describe = (name, value, parents) => {
    if (typeof value === "function") {
      const schema = value._isCtFactory ? value.inputSchema : undefined;
      if (typeof schema !== "object" || schema === null) return { name, kind: "function" };
      return { name, kind: "factory", input: typeOf(schema), options: flatten(schema, "", []) };
    }
    if (typeof value !== "object" || value === null || Array.isArray(value) ||
        parents.includes(value) || parents.length >= maxDepth)
      return { name, kind: "constant" };
    const members = Object.keys(value).map((key) =>
      describe(name + "." + key, value[key], [...parents, value]));
    return members.some((m) => m.kind !== "constant")
      ? { name, kind: "object", members }
      : { name, kind: "constant" };
  };

  const pkg = globalThis.__ct_package;
  return JSON.stringify(Object.keys(pkg).map((name) => describe(name, pkg[name], [])));
})()
