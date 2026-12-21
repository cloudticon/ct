// Fake cloudticon/k8s runtime for the custom resource validation tests.
// withHook = true registers the schema through the runtime hook, like
// releases of cloudticon/k8s that register schemas.

type Opts = { spec?: any };

export function resource(apiVersion: string, kind: string, opts: Opts) {
  (globalThis as any).__ct_registerSchema?.(apiVersion, kind, { spec: opts.spec });
  return (args: Record<string, any>) => {
    const { name, namespace, ...spec } = args;
    const manifest = { apiVersion, kind, metadata: { name, namespace }, spec };
    (globalThis as any).__ct_resources.push(manifest);
    return manifest;
  };
}

// The OpenAPI object a generated factory passes for its spec.
export const widgetSpec = {
  type: "object",
  properties: {
    size: { type: "integer" },
    mode: { type: "string", enum: ["fast", "slow"] },
    port: { "x-kubernetes-int-or-string": true },
  },
  required: ["size"],
};
