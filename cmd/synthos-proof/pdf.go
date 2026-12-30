package main

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/go-pdf/fpdf"
	"github.com/skip2/go-qrcode"

	"synthos-collective/internal/chain"
)

const (
	verifyBaseURL       = "https://ishamwilliamsblockchains.com/verify"
	footerTitleText     = "SYNTHOS Proof™ — Blockchain File Timestamping"
	footerLineText      = "A tamper-proof record that your file existed, unchanged, on a specific date."
	testnetWatermarkTxt = "TESTNET — NOT A REAL PROOF"
	mainnetChainID      = "synthos-mainnet-1"
)

// GenerateCertificatePDF renders a branded SYNTHOS Proof™ PDF certificate
// containing the document header/details, fingerprint, tx_id, block height,
// UTC timestamp, chain ID, sealer/sink addresses, a QR code linking to
// ishamwilliamsblockchains.com/verify, and the required disclaimer.
func GenerateCertificatePDF(rec ProofRecord) ([]byte, error) {
	verifyURL := fmt.Sprintf("%s?tx=%s&hash=%s", verifyBaseURL, rec.TxID, rec.Hash)
	qrPNG, err := qrcode.Encode(verifyURL, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("generate qr code: %w", err)
	}

	displayTitle := rec.DisplayTitle()
	description := strings.TrimSpace(rec.Description)
	fileName := strings.TrimSpace(rec.FileName)

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(18, 18, 18)
	pdf.SetAutoPageBreak(false, 0)
	pdf.AddPage()

	tr := pdf.UnicodeTranslatorFromDescriptor("")
	pdfText := func(s string) string {
		s = strings.ReplaceAll(s, "\u2011", "-")
		return tr(s)
	}

	// Measure Line 3 (<title>) so the dark header bar scales cleanly without clipping.
	titleFontSize := 16.0
	titleLineH := 6.8
	if utf8.RuneCountInString(displayTitle) > 58 {
		titleFontSize = 13.5
		titleLineH = 5.8
	}
	pdf.SetFont("Helvetica", "B", titleFontSize)
	titleLines := pdf.SplitLines([]byte(pdfText(displayTitle)), 174)
	titleLineCount := len(titleLines)
	if titleLineCount < 1 {
		titleLineCount = 1
	}
	titleBlockH := float64(titleLineCount) * titleLineH

	const (
		headerTopPad    = 7.0
		line1H          = 5.5
		line2H          = 5.0
		titleGapTop     = 1.5
		titleGapBottom  = 1.5
		line4H          = 5.0
		headerBottomPad = 6.5
	)
	headerH := headerTopPad + line1H + line2H + titleGapTop + titleBlockH + titleGapBottom + line4H + headerBottomPad

	// Top accent bar
	pdf.SetFillColor(18, 28, 48)
	pdf.Rect(0, 0, 210, headerH, "F")

	// Exact 4-line header:
	// Line 1: SYNTHOS Proof™
	// Line 2: Official Blockchain Timestamp Certificate of
	// Line 3 (large, bold): <title>
	// Line 4: SYNTHOS Collective™
	curY := headerTopPad
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Helvetica", "B", 11)
	pdf.SetXY(18, curY)
	pdf.CellFormat(174, line1H, pdfText("SYNTHOS Proof™"), "", 1, "L", false, 0, "")
	curY += line1H

	pdf.SetTextColor(200, 212, 232)
	pdf.SetFont("Helvetica", "", 9.5)
	pdf.SetXY(18, curY)
	pdf.CellFormat(174, line2H, pdfText("Official Blockchain Timestamp Certificate of"), "", 1, "L", false, 0, "")
	curY += line2H + titleGapTop

	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Helvetica", "B", titleFontSize)
	pdf.SetXY(18, curY)
	pdf.MultiCell(174, titleLineH, pdfText(displayTitle), "", "L", false)
	curY += titleBlockH + titleGapBottom

	pdf.SetTextColor(200, 212, 232)
	pdf.SetFont("Helvetica", "", 9.5)
	pdf.SetXY(18, curY)
	pdf.CellFormat(174, line4H, pdfText("SYNTHOS Collective™"), "", 1, "L", false, 0, "")

	bodyStartY := headerH + 6.5
	if rec.ChainID != mainnetChainID {
		bodyStartY = headerH + 13.0
	}
	pdf.SetXY(18, bodyStartY)

	writeSectionHeading := func(heading string) {
		pdf.SetTextColor(20, 28, 40)
		pdf.SetFont("Helvetica", "B", 11.5)
		pdf.CellFormat(174, 6.5, pdfText(heading), "", 1, "L", false, 0, "")
		pdf.SetDrawColor(200, 210, 225)
		pdf.Line(18, pdf.GetY(), 192, pdf.GetY())
		pdf.Ln(3)
	}

	writeField := func(label, value string, mono bool) {
		pdf.SetFont("Helvetica", "B", 8.5)
		pdf.SetTextColor(90, 102, 120)
		pdf.CellFormat(174, 4.2, pdfText(label), "", 1, "L", false, 0, "")

		if mono {
			pdf.SetFont("Courier", "", 9)
		} else {
			pdf.SetFont("Helvetica", "", 9.8)
		}
		pdf.SetTextColor(18, 24, 34)
		pdf.MultiCell(174, 4.6, pdfText(value), "", "L", false)
		pdf.Ln(1.8)
	}

	// Document section
	writeSectionHeading("Document")
	writeField("Title", displayTitle, false)
	if description != "" {
		writeField("Description", description, false)
	}
	if fileName != "" {
		writeField("Original file name", fileName, true)
	} else {
		pdf.SetFont("Helvetica", "B", 8.5)
		pdf.SetTextColor(90, 102, 120)
		pdf.CellFormat(174, 4.2, pdfText("Original file name"), "", 1, "L", false, 0, "")
		pdf.SetFont("Helvetica", "I", 9.5)
		pdf.SetTextColor(115, 125, 140)
		pdf.MultiCell(174, 4.6, pdfText("Not recorded"), "", "L", false)
		pdf.Ln(1.8)
	}

	pdf.Ln(2.5)

	// Sealed Proof Details section
	writeSectionHeading("Sealed Proof Details")
	writeField("Document Fingerprint (SHA-256)", rec.Hash, true)
	writeField("Transaction ID (tx_id)", rec.TxID, true)
	writeField("Block Height", fmt.Sprintf("%d", rec.Height), false)
	writeField("Block Date & Time (UTC)", rec.BlockTimeUTC, false)
	writeField("Chain ID", rec.ChainID, false)
	writeField("Official Sealer Address", rec.Sealer, true)
	writeField("Proof Sink Address", string(chain.ProofSinkAddress), true)

	pdf.Ln(2.5)

	// QR Code section
	qrY := pdf.GetY()
	const qrSize = 40.0
	if qrY+qrSize > 266 {
		qrY = 266 - qrSize
	}
	pdf.RegisterImageOptionsReader("verify-qr", fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, bytes.NewReader(qrPNG))
	pdf.ImageOptions("verify-qr", 18, qrY, qrSize, qrSize, false, fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, 0, verifyURL)

	pdf.SetXY(64, qrY+3)
	pdf.SetFont("Helvetica", "B", 10.5)
	pdf.SetTextColor(18, 28, 48)
	pdf.CellFormat(128, 5.8, pdfText("Independent On-Chain Verification"), "", 1, "L", false, 0, "")

	pdf.SetX(64)
	pdf.SetFont("Helvetica", "", 8.8)
	pdf.SetTextColor(65, 75, 90)
	pdf.MultiCell(128, 4.5, pdfText("Scan the QR code or visit the verification link below to independently verify this proof against the SYNTHOS blockchain:"), "", "L", false)

	pdf.Ln(1)
	pdf.SetX(64)
	pdf.SetFont("Courier", "", 7.5)
	pdf.SetTextColor(25, 80, 160)
	pdf.MultiCell(128, 4.0, pdfText(verifyURL), "", "L", false)

	// Footer
	pdf.SetDrawColor(210, 215, 225)
	pdf.Line(18, 271, 192, 271)
	pdf.SetXY(18, 273.5)
	pdf.SetFont("Helvetica", "B", 9)
	pdf.SetTextColor(55, 65, 80)
	pdf.CellFormat(174, 4.5, pdfText(footerTitleText), "", 1, "C", false, 0, "")
	pdf.SetX(18)
	pdf.SetFont("Helvetica", "I", 8.8)
	pdf.SetTextColor(80, 90, 105)
	pdf.CellFormat(174, 4.5, pdfText(footerLineText), "", 0, "C", false, 0, "")

	// Testnet watermark whenever chain_id is not synthos-mainnet-1
	if rec.ChainID != mainnetChainID {
		pdf.SetFillColor(200, 35, 35)
		pdf.Rect(0, headerH, 210, 8, "F")
		pdf.SetXY(18, headerH+1)
		pdf.SetFont("Helvetica", "B", 10)
		pdf.SetTextColor(255, 255, 255)
		pdf.CellFormat(174, 6, pdfText(testnetWatermarkTxt), "", 0, "C", false, 0, "")

		pdf.SetAlpha(0.18, "Normal")
		pdf.SetFont("Helvetica", "B", 34)
		pdf.SetTextColor(200, 30, 30)
		pdf.TransformBegin()
		pdf.TransformRotate(32, 105, 165)
		pdf.SetXY(10, 158)
		pdf.CellFormat(190, 14, pdfText(testnetWatermarkTxt), "", 0, "C", false, 0, "")
		pdf.TransformEnd()
		pdf.SetAlpha(1.0, "Normal")
	}

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, fmt.Errorf("render pdf: %w", err)
	}
	return out.Bytes(), nil
}
