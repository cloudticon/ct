// Minimal runtime for the ct gen tests: resource() and the z schema builders
// generated modules call (a trimmed copy of cloudticon/k8s resource.ts and
// schema.ts, with intOrString and unknown).

export interface TypeDef {
  type?: string;
  optional?: boolean;
  enum?: string[];
  items?: TypeDef;
  additionalProperties?: TypeDef;
  properties?: Record<string, TypeDef>;
  required?: string[];
  intOrString?: boolean;
}

export interface ZType<T = unknown> {
  readonly _def: TypeDef;
  readonly _output: T;
  optional(): ZType<T | undefined>;
}

function createType<T = unknown>(def: TypeDef): ZType<T> {
  return {
    _def: def,
    optional: () => createType<T | undefined>({ ...def, optional: true }),
  } as ZType<T>;
}

export const z = {
  string: (): ZType<string> => createType<string>({ type: "string" }),
  number: (): ZType<number> => createType<number>({ type: "integer" }),
  boolean: (): ZType<boolean> => createType<boolean>({ type: "boolean" }),
  intOrString: (): ZType<number | string> =>
    createType<number | string>({ intOrString: true }),
  unknown: (): ZType<unknown> => createType<unknown>({}),
  enum: <const T extends readonly string[]>(values: T): ZType<T[number]> =>
    createType<T[number]>({ type: "string", enum: [...values] }),
  array: <T>(itemType: ZType<T>): ZType<T[]> =>
    createType<T[]>({ type: "array", items: itemType._def }),
  record: <T>(valueType: ZType<T>): ZType<Record<string, T>> =>
    createType<Record<string, T>>({
      type: "object",
      additionalProperties: valueType._def,
    }),
  object: <T extends Record<string, ZType<any>>>(shape: T): ZType<any> => {
    const properties: Record<string, TypeDef> = {};
    const required: string[] = [];
    for (const [key, val] of Object.entries(shape)) {
      properties[key] = val._def;
      if (!val._def.optional) required.push(key);
    }
    return createType<any>({ type: "object", properties, required });
  },
};

type Shape = Record<string, ZType<any>>;

export interface ResourceOpts {
  scope?: "Namespaced" | "Cluster";
  shortNames?: string[];
  spec?: Shape;
  topLevel?: Shape;
  status?: Shape;
}

export function resource(apiVersion: string, kind: string, opts: ResourceOpts) {
  const scope = opts.scope ?? "Namespaced";
  const hasSpec = opts.spec !== undefined;
  const topLevelKeys = new Set(Object.keys(opts.topLevel ?? {}));
  return (args: Record<string, any>) => {
    const { name, namespace, labels, annotations, ...fields } = args;
    const metadata: Record<string, unknown> = { name };
    if (namespace !== undefined) metadata.namespace = namespace;
    if (labels !== undefined) metadata.labels = labels;
    if (annotations !== undefined) metadata.annotations = annotations;
    const manifest: Record<string, unknown> = { apiVersion, kind, metadata };
    const spec: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(fields)) {
      if (hasSpec && !topLevelKeys.has(key)) spec[key] = value;
      else manifest[key] = value;
    }
    if (hasSpec) manifest.spec = spec;
    if (scope === "Cluster") manifest.__ctts_scope = "cluster";
    (globalThis as any).__ct_resources.push(manifest);
    return manifest;
  };
}
