import { z } from "zod";

export const conduitMethodSchema = z.enum(["GET", "POST", "PUT", "PATCH", "DELETE"]).default("GET");

/** How a step's body is encoded. Omitted means `json`. */
export const conduitBodyTypeSchema = z.enum(["json", "form", "text", "binary_from_base64"]);

/** What a run returns: any body type but `form`. Omitted means `json`. */
export const conduitOutputTypeSchema = conduitBodyTypeSchema.exclude(["form"]);

export const conduitBodySchema = z.strictObject({
  type: conduitBodyTypeSchema.optional(),
  transform: z.string().min(1),
});

export const conduitOutputSchema = conduitBodySchema.extend({
  type: conduitOutputTypeSchema.optional(),
});

/** The most seconds a step may ask for. */
const MAX_TIMEOUT = 300;

export const conduitStepSchema = z.object({
  id: z.string().min(1),
  url: z.string().min(1),
  method: conduitMethodSchema,
  headers: z.record(z.string(), z.string()).optional(),
  query_transform: z.string().optional(),
  body: conduitBodySchema.optional(),
  /** @deprecated Use `body`. The same as a `json` body with this transform. */
  body_transform: z.string().optional(),
  needs: z.array(z.string()).optional(),
  cache_ttl: z.number().min(0).optional(),
  /** Seconds the request may take, 10 by default. */
  timeout: z.number().positive().max(MAX_TIMEOUT).optional(),
  output_schema: z.unknown().optional(),
});

const conduitStepsSchema = z
  .array(conduitStepSchema)
  .min(1)
  .superRefine((steps, ctx) => {
    const ids = new Set(steps.map((step) => step.id));
    steps.forEach((step, i) => {
      if (step.body !== undefined && step.body_transform !== undefined) {
        ctx.addIssue({
          code: "custom",
          message: `Step "${step.id}" has both body and body_transform; use body`,
          path: ["steps", i, "body_transform"],
        });
      }
      (step.needs ?? []).forEach((dep, j) => {
        if (!ids.has(dep)) {
          ctx.addIssue({
            code: "custom",
            message: `Step "${step.id}" needs unknown step "${dep}"`,
            path: ["steps", i, "needs", j],
          });
        }
      });
    });
    const counts = new Map<string, number>();
    steps.forEach((step) => counts.set(step.id, (counts.get(step.id) ?? 0) + 1));
    steps.forEach((step, i) => {
      if ((counts.get(step.id) ?? 0) > 1) {
        ctx.addIssue({
          code: "custom",
          message: `Duplicate step id "${step.id}"`,
          path: ["steps", i, "id"],
        });
      }
    });
  });

export const conduitSchema = z
  .strictObject({
    $schema: z.string().optional(),
    name: z.string().min(1),
    description: z.string().optional(),
    input_schema: z.unknown().optional(),
    output_schema: z.unknown().optional(),
    steps: conduitStepsSchema,
    output: conduitOutputSchema.optional(),
    /** @deprecated Use `output`. The same as a `json` output with this transform. */
    output_transform: z.string().min(1).optional(),
  })
  .superRefine((def, ctx) => {
    if ((def.output === undefined) === (def.output_transform === undefined)) {
      ctx.addIssue({
        code: "custom",
        message: def.output
          ? "output and output_transform are both set; use output"
          : "output is required",
        path: ["output"],
      });
    }
  });

export type ConduitMethod = z.infer<typeof conduitMethodSchema>;
export type ConduitBodyType = z.infer<typeof conduitBodyTypeSchema>;
export type ConduitOutputType = z.infer<typeof conduitOutputTypeSchema>;
export type ConduitBody = z.infer<typeof conduitBodySchema>;
export type ConduitOutput = z.infer<typeof conduitOutputSchema>;
export type ConduitStep = z.infer<typeof conduitStepSchema>;
export type Conduit = z.infer<typeof conduitSchema>;

export function parseConduit(raw: unknown): Conduit {
  return conduitSchema.parse(raw);
}
